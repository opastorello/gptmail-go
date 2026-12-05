// Command gptmail gives terminal access to disposable GPTMail inboxes.
//
//	gptmail domains [-new DAYS]
//	gptmail new [-local NAME] [-domain DOMAIN | -newest]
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
  gptmail domains [-new DAYS]                   list the domains (-new: only those added in the
                                                last DAYS days, newest first)
  gptmail new [-local NAME] [-domain DOMAIN]    create an inbox and print its address
  gptmail new -newest                           ... on the domain the site added most recently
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
		fs := flag.NewFlagSet("domains", flag.ExitOnError)
		days := fs.Float64("new", 0, "only domains added in the last DAYS days, newest first")
		_ = fs.Parse(args[1:])
		var ds []gptmail.Domain
		if *days > 0 {
			ds, err = c.NewDomains(ctx, time.Duration(*days*24*float64(time.Hour)))
		} else {
			ds, err = c.Domains(ctx)
		}
		if err != nil {
			return err
		}
		for _, d := range ds {
			added := "?"
			if !d.AddedAt.IsZero() {
				added = d.AddedAt.Format("2006-01-02 15:04")
			}
			line := added + "  " + d.Name
			if d.Wildcard {
				line += "  (*.)"
			}
			fmt.Println(line)
		}

	case "new":
		fs := flag.NewFlagSet("new", flag.ExitOnError)
		local := fs.String("local", "", "name before the @ (random if omitted)")
		domain := fs.String("domain", "", "domain to use (random if omitted)")
		newest := fs.Bool("newest", false, "use the domain the site added most recently")
		_ = fs.Parse(args[1:])
		if *newest {
			if *domain != "" {
				return fmt.Errorf("use either -domain or -newest, not both")
			}
			ds, err := c.NewDomains(ctx, 100*365*24*time.Hour)
			if err != nil {
				return err
			}
			if len(ds) == 0 {
				return fmt.Errorf("the site did not report when its domains were added")
			}
			*domain = ds[0].Name
		}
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
