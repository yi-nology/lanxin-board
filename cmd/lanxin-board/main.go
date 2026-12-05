package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/oekit/oekit"
	"github.com/oekit/pkg/cli"
)

var version = "dev"

func main() {
	app := &cli.App{
		Name:    "lanxin-board",
		Version: version,
		Commands: []cli.Command{
			{Name: "version", Summary: "打印版本", Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
				fmt.Fprintln(stdout, version+" (oekit BOM "+oekit.Version+")")
				return cli.ExitOK
			}},
		},
	}
	os.Exit(app.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}
