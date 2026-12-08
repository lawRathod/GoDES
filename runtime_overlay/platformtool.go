//go:build ignore

// Command platformtool answers, for each GOROOT source file, which GOOS/GOARCH
// targets compile it. mkpatch.py runs it with `go run` and JSON on stdin/stdout.
//
// The answer comes from go/build, so filename suffixes (_linux_amd64.go) and
// //go:build constraints get the same evaluation the go command uses. A
// hand-written suffix regex would miss constraints and drift from the tool.
package main

import (
	"encoding/json"
	"fmt"
	"go/build"
	"os"
	"path/filepath"
)

type target struct {
	GOOS   string `json:"goos"`
	GOARCH string `json:"goarch"`
}

type request struct {
	Targets []target `json:"targets"`
	Files   []string `json:"files"`
}

type response struct {
	// Files maps a source path to "goos/goarch" -> compiled.
	Files map[string]map[string]bool `json:"files"`
}

func main() {
	var req request
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		fail("decode request: %v", err)
	}
	if len(req.Targets) == 0 {
		fail("no targets requested")
	}
	resp := response{Files: make(map[string]map[string]bool, len(req.Files))}
	for _, file := range req.Files {
		dir, name := filepath.Dir(file), filepath.Base(file)
		byTarget := make(map[string]bool, len(req.Targets))
		for _, t := range req.Targets {
			ctxt := build.Default
			ctxt.GOOS = t.GOOS
			ctxt.GOARCH = t.GOARCH
			// A stdlib file is either compiled or not; MatchFile evaluates
			// the name suffix and the build constraint together.
			ok, err := ctxt.MatchFile(dir, name)
			if err != nil {
				fail("%s on %s/%s: %v", file, t.GOOS, t.GOARCH, err)
			}
			byTarget[t.GOOS+"/"+t.GOARCH] = ok
		}
		resp.Files[file] = byTarget
	}
	if err := json.NewEncoder(os.Stdout).Encode(resp); err != nil {
		fail("encode response: %v", err)
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "platformtool: "+format+"\n", args...)
	os.Exit(1)
}
