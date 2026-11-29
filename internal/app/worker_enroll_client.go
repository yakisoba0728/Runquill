package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func workerEnrollCommand(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("runquill worker enroll", flag.ContinueOnError)
	name := flags.String("name", os.Getenv("RUNQUILL_WORKER_NAME"), "configured agent host name")
	manager := flags.String("manager", os.Getenv("RUNQUILL_WORKER_URL"), "manager HTTPS origin")
	tokenFile := flags.String("token-file", os.Getenv("RUNQUILL_WORKER_TOKEN_FILE"), "private file for the new worker token")
	code := flags.String("code", "", "one-time enrollment code from the Runquill panel; prefer --code-file, which keeps it out of ps and shell history")
	codeFile := flags.String("code-file", "", "read the enrollment code from FILE, or from standard input with -")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *codeFile != "" {
		if *code != "" {
			return errors.New("use --code or --code-file, not both")
		}
		value, err := readEnrollmentCode(*codeFile, os.Stdin)
		if err != nil {
			return fmt.Errorf("read enrollment code: %w", err)
		}
		*code = value
	}
	if flags.NArg() != 0 || !validHex32(*code) || *tokenFile == "" {
		return errors.New("use runquill worker enroll --name NAME --manager ORIGIN --token-file FILE --code-file FILE|-")
	}
	endpoint, err := workerEndpoint(*manager, *name)
	if err != nil {
		return err
	}
	target := docker{worker: *name}
	engine, err := target.engineID(ctx)
	if err != nil {
		return err
	}
	if !validEngineID(engine) {
		return errors.New("Docker reported an invalid engine ID")
	}
	if err := prepareWorkerToken(*tokenFile); err != nil {
		return err
	}
	token, release, err := lockWorkerToken(*tokenFile)
	if err != nil {
		return err
	}
	defer release()
	body, err := json.Marshal(workerAuthority{Engine: engine, Digest: workerDigest(token)})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(endpoint, "/poll")+"/enroll", bytes.NewReader(body))
	if err != nil {
		return errors.New("build worker enrollment request")
	}
	req.Header.Set("Authorization", "Bearer "+*code)
	req.Header.Set("Content-Type", "application/json")
	res, err := workerHTTPClient().Do(req)
	if err != nil {
		return fmt.Errorf("contact manager for enrollment: %w. If the manager accepted the code, start the worker with the saved token file", err)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusNoContent:
		return nil
	case http.StatusUnauthorized:
		return errors.New("worker enrollment code was rejected. If the manager already accepted it, start the worker with the saved token file")
	case http.StatusConflict:
		return errors.New("this Docker engine or worker credential is already in use")
	case http.StatusPreconditionFailed:
		return errors.New("rotate the worker credentials from the Docker engine it enrolled with. To move the worker to another engine, revoke its credentials in the panel and enroll it again")
	default:
		return fmt.Errorf("worker enrollment returned HTTP %d", res.StatusCode)
	}
}

// readEnrollmentCode reads the first line of name, or of stdin for "-", so a pasted code needs no Ctrl-D.
func readEnrollmentCode(name string, stdin io.Reader) (string, error) {
	r := stdin
	if name != "-" {
		f, err := os.Open(name)
		if err != nil {
			return "", err
		}
		defer f.Close()
		r = f
	}
	line, err := bufio.NewReader(io.LimitReader(r, 256)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func prepareWorkerToken(filename string) error {
	_, err := os.Lstat(filename)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Keep the token locally before contacting the manager, so a lost reply is recoverable.
	if errors.Is(err, os.ErrNotExist) {
		if err := writeSetupFile(filename, []byte(workerSecret()+"\n")); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("write private worker token: %w", err)
		}
	}
	dir, err := os.Open(filepath.Dir(filename))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
