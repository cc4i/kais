package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/cc4i/kais/kaiscore/pkg/agent"
	"github.com/cc4i/kais/kaiscore/pkg/config"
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

func newLocalContextManagerWithOptions(kubeconfigPath, contextOverride string, opts k8s.KubeContextOptions) (engine.ContextManager, error) {
	mgr, err := k8s.NewKubeContextManagerWithOptions(kubeconfigPath, contextOverride, opts)
	if err != nil {
		return nil, err
	}
	return mgr, nil
}

func runMain(ctx context.Context, deps cliDeps, args []string) error {
	cmd := newRootCmd(deps)
	if args != nil {
		cmd.SetArgs(args)
	}
	return cmd.ExecuteContext(ctx)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := runMain(ctx, cliDeps{
		stdin:                         os.Stdin,
		stdout:                        os.Stdout,
		stderr:                        os.Stderr,
		stopSignal:                    stop,
		readerFactory:                 k8s.NewDirectReaderFromKubeconfig,
		contextManagerFactory:         newLocalContextManager,
		contextManagerWithOptsFactory: newLocalContextManagerWithOptions,
		ollamaProbe:                   config.DefaultOllamaProbe,
		vertexProbe:                   agent.ResolveVertexProjectAndADC,
	}, nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
