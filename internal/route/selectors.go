// Package route defines the pool, OS and size selectors in a Runquill job label.
package route

import (
	"errors"
	"regexp"
	"strings"
)

const (
	DefaultPool = "default"
	// MaxSuffix reserves space within the 100 character label for a 19-digit
	// run ID, a 3-digit attempt and a 3-digit matrix index.
	MaxSuffix = 100 - len("runquill-") - 19 - 1 - 3 - 1 - 4
)

var (
	poolNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	osNamePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	ErrInvalidOS    = errors.New("invalid runner OS label suffix (use os__NAME__JOB or pool__POOL__os__NAME__JOB)")
	ErrInvalidSize  = errors.New("invalid runner size label suffix (use size__SIZE__JOB, after any pool__POOL__ and os__NAME__)")
)

func ValidPoolName(name string) bool {
	return poolNamePattern.MatchString(name)
}

// ValidSizeName reports whether name can be a runner size: 1 to 32 lowercase letters, digits or hyphens, like a pool.
func ValidSizeName(name string) bool {
	return poolNamePattern.MatchString(name)
}

// SplitSuffix reads the selectors at the start of a route suffix (the part after runquill-RUN-ATTEMPT-):
// JOB, pool__POOL__JOB, os__NAME__JOB or pool__POOL__os__NAME__JOB.
func SplitSuffix(suffix string) (pool, osName, rest string, err error) {
	rest = suffix
	if requested, ok := strings.CutPrefix(rest, "pool__"); ok {
		selected, after, found := strings.Cut(requested, "__")
		if !found || after == "" || !ValidPoolName(selected) {
			return "", "", "", errors.New("invalid worker pool label suffix (use pool__POOL__JOB)")
		}
		pool, rest = selected, after
	}
	if requested, ok := strings.CutPrefix(rest, "os__"); ok {
		selected, after, found := strings.Cut(requested, "__")
		if !found || after == "" || !osNamePattern.MatchString(selected) {
			return "", "", "", ErrInvalidOS
		}
		osName, rest = selected, after
	}
	return pool, osName, rest, nil
}

// Selectors are the selectors of a route suffix and the job part after them.
type Selectors struct {
	Pool, OS, Size, Job string
}

// Select reads every selector at the start of a route suffix, in the order pool__POOL__, os__NAME__ and
// size__SIZE__, each optional: pool__POOL__os__NAME__size__SIZE__JOB at most. A selector out of this order
// stays in Job.
func Select(suffix string) (Selectors, error) {
	pool, osName, rest, err := SplitSuffix(suffix)
	if err != nil {
		return Selectors{}, err
	}
	size, job, err := SplitSize(rest)
	if err != nil {
		return Selectors{}, err
	}
	return Selectors{Pool: pool, OS: osName, Size: size, Job: job}, nil
}

// SplitSize reads an optional size__SIZE__ selector at the start of rest, the part SplitSuffix leaves.
func SplitSize(rest string) (size, job string, err error) {
	requested, ok := strings.CutPrefix(rest, "size__")
	if !ok {
		return "", rest, nil
	}
	selected, after, found := strings.Cut(requested, "__")
	if !found || after == "" || !ValidSizeName(selected) {
		return "", "", ErrInvalidSize
	}
	return selected, after, nil
}

// MisplacedSelector reports whether a job part still starts with a selector, which a route reads only in
// the order pool__, os__, size__: such a selector is part of the job name and selects nothing.
func MisplacedSelector(job string) bool {
	for _, prefix := range []string{"pool__", "os__", "size__"} {
		if strings.HasPrefix(job, prefix) {
			return true
		}
	}
	return false
}
