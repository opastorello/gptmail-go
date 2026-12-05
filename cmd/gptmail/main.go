// Command gptmail gives terminal access to disposable GPTMail inboxes.
//
//	gptmail domains
//	gptmail new [-local NAME] [-domain DOMAIN]
//	gptmail list ADDRESS
//	gptmail wait [-timeout 2m] ADDRESS
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/opastorello/gptmail-go"
)

const usage = `Disposable GPTMail inboxes from the terminal.

Usage:
  gptmail domains                               list the available domains
  gptmail new [-local NAME] [-domain DOMAIN]    create an inbox and print its address
  gptmail list ADDRESS                          list every message in an inbox
  gptmail wait [-timeout 2m] ADDRESS            wait for the next message and print it
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Print(usage)
		return nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	c, err := gptmail.New()
	if err != nil {
		return err
	}

	switch args[0] {
	case "domains":
		ds, err := c.Domains(ctx)
		if err != nil {
			return err
		}
		for _, d := range ds {
			if d.Wildcard {
				fmt.Println(d.Name + "  (*.)")
			} else {
				fmt.Println(d.Name)
			}
		}

	case "new":
		fs := flag.NewFlagSet("new", flag.ExitOnError)
		local := fs.String("local", "", "name before the @ (random if omitted)")
		domain := fs.String("domain", "", "domain to use (random if omitted)")
		_ = fs.Parse(args[1:])
		box, err := c.CreateInbox(ctx, *local, *domain)
		if err != nil {
			return err
		}
		fmt.Println(box.Address())

	case "list":
		if len(args) < 2 {
			return fmt.Errorf("list needs an address")
		}
		box, err := c.Inbox(ctx, args[1])
		if err != nil {
			return err
		}
		msgs, err := box.AllMessages(ctx)
		if err != nil {
			return err
		}
		for _, m := range msgs {
			fmt.Printf("%s  %s  %s  [%s]\n", m.ReceivedAt().Format("2006-01-02 15:04:05"), m.Sender, m.Subject, m.ID)
		}

	case "wait":
		fs := flag.NewFlagSet("wait", flag.ExitOnError)
		timeout := fs.Duration("timeout", 2*time.Minute, "how long to wait")
		_ = fs.Parse(args[1:])
		if fs.NArg() < 1 {
			return fmt.Errorf("wait needs an address")
		}
		box, err := c.Inbox(ctx, fs.Arg(0))
		if err != nil {
			return err
		}
		m, err := box.WaitFor(ctx, gptmail.WaitOptions{Timeout: *timeout})
		if err != nil {
			return err
		}
		fmt.Printf("From: %s\nSubject: %s\nCode: %s\n\n%s\n", m.Sender, m.Subject, m.Code(), m.Body())

	default:
		return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
	}
	return nil
}
