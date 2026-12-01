package main

import (
	"fmt"
	"os"

	"github.com/cc4i/kais/kaiscore/pkg/k8s"
)

func main() {
	cmd := newRootCmd(cliDeps{
		stdout:        os.Stdout,
		stderr:        os.Stderr,
		readerFactory: k8s.NewDirectReaderFromKubeconfig,
	})
	if err := cmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
