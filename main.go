package main

import (
	"os"

	"github.com/michaelyang12/spindle/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
