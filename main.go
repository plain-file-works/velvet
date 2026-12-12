package main

import (
	"fmt"
	"os"

	"velvet/internal/app"
)

// main reports startup or session failures to the invoking terminal with a nonzero exit status.
func main() {
	if err := app.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}
