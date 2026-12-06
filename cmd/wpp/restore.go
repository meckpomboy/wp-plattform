package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/meckpomboy/wp-plattform/internal/auth"
	"github.com/meckpomboy/wp-plattform/internal/config"
	"github.com/meckpomboy/wp-plattform/internal/crypto"
	"github.com/meckpomboy/wp-plattform/internal/sites"
)

// restorePanel brings the panel data back on a new server and queues the sites.
// With sitesOnly it only queues the sites that failed before.
func restorePanel(sitesOnly bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	options := siteOptions(cfg)
	if options.Restic == nil {
		return errors.New("no backup target in wpp.env (RESTIC_REPOSITORY)")
	}
	// A running panel holds the database and its port.
	l, err := net.Listen("tcp", config.Listen)
	if err != nil {
		return errors.New("the panel is running; stop it first: systemctl stop wpp")
	}
	defer l.Close()
	ctx := context.Background()

	if !sitesOnly {
		box, err := crypto.LoadKey(cfg.KeyFile)
		if err != nil {
			return err
		}
		snap, err := sites.LatestPanelSnapshot(ctx, options.Restic)
		if err != nil {
			return err
		}
		fmt.Printf("Panel backup %s of %s.\n", snap.ID[:8], snap.Time.Local().Format("2006-01-02 15:04"))
		fmt.Println("It replaces the users and settings of this panel. The old server must not run")
		fmt.Println("against the same backup target any more.")
		fmt.Print("Type yes to continue: ")
		answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if strings.TrimSpace(answer) != "yes" {
			return errors.New("nothing changed")
		}
		result, err := sites.RecoverPanel(ctx, options.Restic, box, cfg.DataDir, snap)
		if err != nil {
			return err
		}
		fmt.Printf("Panel data restored. Sites to rebuild: %s\n", strings.Join(result.Sites, ", "))
		if len(result.Dropped) > 0 {
			fmt.Printf("Staging copies have no backup, clone them again: %s\n", strings.Join(result.Dropped, ", "))
		}
	}

	st, box, err := open(cfg)
	if err != nil {
		return err
	}
	defer st.Close()
	queue, _ := newQueue(st, auth.New(st, box))
	n, err := sites.New(st, box, queue, options).QueueRebuild(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		fmt.Println("No sites to rebuild.")
	}
	fmt.Println("Now start the panel and follow the job \"Server wiederherstellen\":\n  systemctl start wpp")
	return nil
}
