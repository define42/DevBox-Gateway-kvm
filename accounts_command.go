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
	fmt.Fprintln(out, "Stop the gateway and run as the owner of its state directory (DATA_ROOT_DIR).")
	fmt.Fprintln(out, "  init      Create the first administrator and print a private enrollment code.")
	fmt.Fprintln(out, "  recover   Revoke a user's keys and print a new private enrollment code.")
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
	if err := parseCommand(flags, args[1:]); err != nil {
		return err
	}
	if *dataDir == "" || !gateway.ValidDesktopUsername(*user) {
		accountsHelp(out)

		return errCommandUsage
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// Take the same exclusive directory lock as the VM manager. No existing
	// sessions or queued connections may survive local recovery.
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

	// Only the explicitly invoked account command prints this secret. Never
	// generate or log a bootstrap code automatically on service startup.
	_, err = fmt.Fprintf(out, "Private one-time enrollment code for %s (expires in 10 minutes)\n%s\n", *user, code)

	return err
}
