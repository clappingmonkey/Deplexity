package main

import (
	"fmt"
	"io"
)

// section prints a step prompt. Without -v the result follows on the same
// line; with -v the client logs requests to stderr meanwhile, so the prompt
// gets its own line.
func (cmd *ExportCmd) section(prompt string) {
	if cmd.verbose {
		fmt.Println(prompt)
		return
	}
	fmt.Print(prompt)
}

// sectionResult finishes the line started by section.
func (cmd *ExportCmd) sectionResult(w io.Writer, result string) {
	if cmd.verbose {
		fmt.Fprintln(w, "  "+result)
		return
	}
	fmt.Fprintln(w, " "+result)
}

// barBreak leaves the progress bar's line before another message. With -v
// the bar is hidden, so no break is needed.
func barBreak(verbose bool) string {
	if verbose {
		return ""
	}
	return "\n"
}
