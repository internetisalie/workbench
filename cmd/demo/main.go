// Command demo is the product: the one place that says which components and extensions
// there are, and what supplies each service.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"code.internetisalie.net/glimmer/cli"
	"github.com/bankai-tensei/gowaku"
)

func main() {
	exiter := cli.NewExiter()
	// To stderr and as it is: the error can hold the texts of notes that were not saved.
	exiter.OnExit(func(err error) { report(os.Stderr, err) })
	p := program{
		stdout: os.Stdout,
		stderr: os.Stderr,
		window: func(_ view, app gowaku.App) error { return gowaku.Run(app) },
		quit:   gowaku.Quit,
		every:  2 * time.Second,
		after:  time.After,
	}
	exiter.SetError(p.run(context.Background(), os.Args[1:]))
	exiter.Exit()
}

func report(stderr io.Writer, err error) {
	if err != nil {
		fmt.Fprintln(stderr, err)
	}
}
