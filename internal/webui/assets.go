// Package webui embeds the panel and setup wizard assets.
package webui

import (
	"embed"
	"io/fs"
)

// The panel's committed build. The directory keeps its panel v2 name for now;
// panel v1 (panelweb) was removed.
//
//go:embed panelv2
var panel embed.FS

// Panel returns the files used by the live and sample panels.
func Panel() fs.FS {
	files, err := fs.Sub(panel, "panelv2")
	if err != nil {
		panic(err)
	}
	return files
}

//go:embed wizard/wizard.css
var WizardCSS string

//go:embed wizard/wizard.js
var WizardJS string
