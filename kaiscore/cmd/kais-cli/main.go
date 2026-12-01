package main

import (
	"fmt"
	"os"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
)

func newLocalContextManager(kubeconfigPath, contextOverride string) (engine.ContextManager, error) {
	mgr, err := k8s.NewKubeContextManager(kubeconfigPath, contextOverride)
	if err != nil {
		return nil, err
	}
	return mgr, nil
}

func main() {
	cmd := newRootCmd(cliDeps{
		stdout:                os.Stdout,
		stderr:                os.Stderr,
		readerFactory:         k8s.NewDirectReaderFromKubeconfig,
		contextManagerFactory: newLocalContextManager,
	})
	if err := cmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
