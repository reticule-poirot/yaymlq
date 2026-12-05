package cmd

import (
	"encoding/json"
	"fmt"
	"io"
)

// pathJSON is one line of `--paths -o json`: a resolved path and the document
// it is in. A bare path repeats for each document that matches, so a script
// built from it edits the first document over and over (#159); Doc is the
// value to pass to --doc.
//
// One compact object per line, like jsonerr.go's error object and unlike
// render.go's indented value: a stream to read a line at a time.
type pathJSON struct {
	// File is the input the path is in, when a read has several (#472).
	File string `json:"file,omitempty"`
	Doc  int    `json:"doc"`
	Path string `json:"path"`
}

// emitPathsJSON writes one pathJSON per resolved path. results holds the
// rendered path strings queryResults produced for document doc.
func emitPathsJSON(w io.Writer, file string, doc int, results []any) error {
	for _, r := range results {
		p, ok := r.(string)
		if !ok {
			// queryResults only ever puts pathexpr.Format output in here under
			// --paths; anything else means the two have drifted apart.
			return fmt.Errorf("internal: --paths produced a %T, not a path string", r)
		}
		data, err := json.Marshal(pathJSON{File: file, Doc: doc, Path: p})
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(w, string(data)); err != nil {
			return err
		}
	}
	return nil
}
