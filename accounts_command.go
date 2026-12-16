package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/define42/DevBox-Gateway-kvm/internal/config"
	"github.com/define42/DevBox-Gateway-kvm/internal/gateway"
)

func accountsHelp(out io.Writer) {
	fmt.Fprintln(out, "Usage: devbox-kvm accounts <init|recover> -user NAME [-data-dir DIR]")
	fmt.Fprintln(out, "Run as the state directory owner. Stop the gateway for offline commands.")
	fmt.Fprintln(out, "  init      Create the first administrator and print a private enrollment code.")
	fmt.Fprintln(out, "  recover   Revoke a user's keys and print a new private enrollment code.")
	fmt.Fprintln(out, "            Use -online to request recovery from the running local gateway.")
}

func runAccounts(ctx context.Context, args []string, out io.Writer) (commandErr error) {
	if len(args) == 0 {
		accountsHelp(out)

		return errCommandUsage
	}
	action := args[0]
	switch action {
	case "init", "recover":
	case "-h", "-help", "--help":
		accountsHelp(out)

		return flag.ErrHelp
	default:
		accountsHelp(out)

		return errCommandUsage
	}

	flags := flag.NewFlagSet("accounts "+action, flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() { accountsHelp(out) }
	dataDir := flags.String("data-dir", config.NewSettings().Get(config.DATA_ROOT_DIR), "Gateway state directory")
	user := flags.String("user", "", "Permanent account username")
	online := flags.Bool("online", false, "Request recovery from the running gateway's private local socket")
	if err := parseCommand(flags, args[1:]); err != nil {
		return err
	}
	if *dataDir == "" || !gateway.ValidDesktopUsername(*user) || (*online && action != "recover") {
		accountsHelp(out)

		return errCommandUsage
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if *online {
		code, err := gateway.RecoverOnline(ctx, *dataDir, *user)
		if err != nil {
			return fmt.Errorf("local online recovery failed: %w", err)
		}

		return printEnrollmentCode(out, *user, code)
	}

	// Offline commands cannot modify the store while a gateway is running.
	create := action == "init"
	lock, err := gateway.LockStateDirectory(*dataDir, create)
	if err != nil {
		return fmt.Errorf("cannot lock gateway state, stop the service before changing accounts: %w", err)
	}
	defer func() { commandErr = errors.Join(commandErr, lock.Close()) }()

	var code string
	switch action {
	case "init":
		code, err = gateway.InitAccounts(ctx, *dataDir, *user)
	case "recover":
		accounts, openErr := gateway.OpenAccountsContext(ctx, *dataDir, false)
		if openErr != nil {
			return openErr
		}
		defer func() { commandErr = errors.Join(commandErr, accounts.Close()) }()
		account, findErr := accounts.ByName(ctx, *user)
		if findErr != nil {
			return findErr
		}
		code, err = accounts.RecoverLocal(ctx, account.ID)
	}
	if err != nil {
		return err
	}

	return printEnrollmentCode(out, *user, code)
}

func printEnrollmentCode(out io.Writer, username, code string) error {
	// Only the explicitly invoked account command prints this secret. Never
	// generate or log a bootstrap code automatically on service startup.
	_, err := fmt.Fprintf(out, "Private one-time enrollment code for %s (expires in 10 minutes)\n%s\n", username, code)

	return err
}
