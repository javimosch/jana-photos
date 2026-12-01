// jana-photos is a self-hosted photo and video gallery with phone backup.
package main

import (
	"fmt"
	"os"

	"jana-photos/gallery"
	"jana-photos/hub"
)

func main() {
	command := ""
	if len(os.Args) > 1 {
		command = os.Args[1]
	}
	var err error
	switch command {
	case "hub":
		hub.Run(os.Args[2:])
	case "setup":
		err = runSetup(os.Args[2:], os.Stdin, os.Stdout)
	case "serve":
		err = runServe(os.Args[2:], os.Stdout)
	default:
		gallery.Main()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
