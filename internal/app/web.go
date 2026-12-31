package app

import (
	"embed"
	"io/fs"
	"strings"
)

//go:embed assets/index.html
var webIndexHTML string

//go:embed assets/app.css
var webAppCSS string

// webAssetsFS embeds modular frontend sources under assets/js/*.js.
// They are concatenated at startup into a single /assets/app.js response,
// so no Node/build toolchain is required at build or runtime.
//
//go:embed assets/js/*.js
var webAssetsFS embed.FS

func loadEmbeddedAppJS() string {
	entries, err := fs.ReadDir(webAssetsFS, "assets/js")
	if err != nil {
		return ""
	}
	var sb strings.Builder
	for _, e := range entries { // fs.ReadDir returns entries sorted by filename
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".js") {
			continue
		}
		b, err := webAssetsFS.ReadFile("assets/js/" + e.Name())
		if err != nil {
			continue
		}
		sb.Write(b)
		if len(b) > 0 && b[len(b)-1] != '\n' {
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

var webAppJS = loadEmbeddedAppJS()
