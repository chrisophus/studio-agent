// Command preview serves what the sandbox's demo page of studio-agent-web
// needs besides the page: a fake model with scripted replies, and the example
// sessions the page opens. It is run by .sandbox/start.sh, never by a person,
// and reads no key and no config of the user it runs as.
//
//	preview model -listen 127.0.0.1:PORT
//	preview seed -agent studio-agent -cwd DIR -state DIR
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: preview model|seed [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "model":
		err = cmdModel(os.Args[2:])
	case "seed":
		err = cmdSeed(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "preview:", err)
		os.Exit(1)
	}
}

// cmdModel serves the fake model until it is stopped.
func cmdModel(args []string) error {
	fs := flag.NewFlagSet("model", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:0", "the address to serve on")
	_ = fs.Parse(args)
	m, err := fakellm.StartAt(*listen)
	if err != nil {
		return err
	}
	defer m.Close()
	m.Route(reply)
	fmt.Fprintln(os.Stderr, "preview: the model is at", m.URL())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	return nil
}
