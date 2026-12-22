// Command quod-admin manages server-issued access keys and signed-in users.
//
//	quod-admin keys create --name alice [--daily-budget 2.00] [--models gpt,deepseek] [--daily-jobs 30] [--origins https://user.github.io]  # prints the key once
//	quod-admin keys list
//	quod-admin keys revoke alice|k_3f9a1c2b
//	quod-admin users list
//	quod-admin users disable|enable github:12345                # disabling also signs them out
//	quod-admin db backup FILE                                   # consistent copy, safe while the server runs
//
// Changes take effect on the running server's next request.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"mathprover/internal/auth"
)

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  quod-admin keys create --name NAME [--daily-budget USD] [--models PATTERNS] [--daily-jobs N] [--origins URLS] [--db quod.db]
  quod-admin keys list   [--db quod.db]
  quod-admin keys revoke ID|NAME [--db quod.db]
  quod-admin users list [--db quod.db]
  quod-admin users disable|enable USER_ID [--db quod.db]
  quod-admin db backup FILE [--db quod.db]`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 3 || (os.Args[1] != "keys" && os.Args[1] != "db" && os.Args[1] != "users") {
		usage()
	}
	cmd, args := os.Args[2], os.Args[3:]
	if os.Args[1] != "keys" {
		cmd = os.Args[1] + "-" + cmd
	}
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	dbPath := fs.String("db", "quod.db", "SQLite database (same as the server's -db)")
	store := func() *auth.KeyStore {
		s, err := auth.OpenKeyStore(*dbPath)
		if err != nil {
			fail(err)
		}
		return s
	}
	switch cmd {
	case "create":
		name := fs.String("name", "", "who the key is for (required)")
		budget := fs.Float64("daily-budget", 0, "USD per UTC day for this key; 0 = only server-wide caps")
		models := fs.String("models", "", "comma-separated name patterns of the models this key may use (e.g. gpt,deepseek); empty = all")
		jobs := fs.Int("daily-jobs", 0, "jobs per UTC day for this key; 0 = no cap")
		origins := fs.String("origins", "", "comma-separated browser origins this key may be used from (e.g. https://user.github.io); requests without a matching Origin header are refused; empty = any")
		_ = fs.Parse(args)
		s := store()
		defer s.Close()
		var patterns []string
		if *models != "" {
			patterns = strings.Split(*models, ",")
		}
		var origs []string
		if *origins != "" {
			origs = strings.Split(*origins, ",")
		}
		secret, k, err := s.Create(*name, auth.KeyOptions{DailyBudgetUSD: *budget, AllowedModels: patterns, DailyJobs: *jobs, AllowedOrigins: origs})
		if err != nil {
			fail(err)
		}
		// Only the secret goes to stdout, so `quod-admin keys create ... > file` works.
		fmt.Fprintf(os.Stderr, "created %s (%s); this key is shown only once:\n", k.ID, k.Name)
		fmt.Println(secret)
	case "list":
		_ = fs.Parse(args)
		s := store()
		defer s.Close()
		ks, err := s.List()
		if err != nil {
			fail(err)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tCREATED\tDAILY BUDGET\tDAILY JOBS\tMODELS\tORIGINS\tSTATUS")
		for _, k := range ks {
			status, budget, jobs, models, origins := "active", "-", "-", "all", "any"
			if len(k.AllowedOrigins) > 0 {
				origins = strings.Join(k.AllowedOrigins, ",")
			}
			if k.DailyJobs > 0 {
				jobs = fmt.Sprint(k.DailyJobs)
			}
			if len(k.AllowedModels) > 0 {
				models = strings.Join(k.AllowedModels, ",")
			}
			if k.Revoked != nil {
				status = "revoked " + k.Revoked.Format(time.DateOnly)
			}
			if k.DailyBudgetUSD > 0 {
				budget = fmt.Sprintf("$%.2f", k.DailyBudgetUSD)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", k.ID, k.Name, k.Created.Format(time.DateOnly), budget, jobs, models, origins, status)
		}
		tw.Flush()
	case "revoke":
		// accept the target before or after flags
		target := ""
		if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
			target, args = args[0], args[1:]
		}
		_ = fs.Parse(args)
		if target == "" {
			target = fs.Arg(0)
		}
		if target == "" {
			usage()
		}
		s := store()
		defer s.Close()
		k, err := s.Revoke(target)
		if err != nil {
			fail(err)
		}
		fmt.Printf("revoked %s (%s)\n", k.ID, k.Name)
	case "users-list":
		_ = fs.Parse(args)
		s := store()
		defer s.Close()
		users, err := s.Users()
		if err != nil {
			fail(err)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tFIRST SIGN-IN\tLAST SIGN-IN\tSTATUS")
		for _, u := range users {
			status := "active"
			if u.Disabled != nil {
				status = "disabled " + u.Disabled.Format(time.DateOnly)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", u.ID, u.Name, u.Created.Format(time.DateOnly), u.LastLogin.Format(time.DateOnly), status)
		}
		tw.Flush()
	case "users-disable", "users-enable":
		target := ""
		if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
			target, args = args[0], args[1:]
		}
		_ = fs.Parse(args)
		if target == "" {
			target = fs.Arg(0)
		}
		if target == "" {
			usage()
		}
		s := store()
		defer s.Close()
		if err := s.SetUserDisabled(target, cmd == "users-disable"); err != nil {
			fail(err)
		}
		fmt.Printf("%sd %s\n", strings.TrimPrefix(cmd, "users-"), target)
	case "db-backup":
		dst := ""
		if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
			dst, args = args[0], args[1:]
		}
		_ = fs.Parse(args)
		if dst == "" {
			dst = fs.Arg(0)
		}
		if dst == "" {
			usage()
		}
		s := store()
		defer s.Close()
		if err := s.Backup(dst); err != nil {
			fail(err)
		}
		fmt.Printf("backed up %s to %s\n", *dbPath, dst)
	default:
		usage()
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "quod-admin:", err)
	os.Exit(1)
}
