package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"github.com/thedavidweng/immich-amazon-sync/internal/amazonlogin"
	"github.com/thedavidweng/immich-amazon-sync/internal/config"
	"github.com/thedavidweng/immich-amazon-sync/internal/service"
)

const loginSteps = `Open this address in a browser and sign in to Amazon:

%s

Amazon then shows a page that looks like an error. Copy that page's full
address, paste it here and press Enter:
`

// singleAccount runs a command that acts on exactly one configured account.
func singleAccount(load func() (config.Config, error), run func(*cobra.Command, config.Config, config.Account) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		cfg, err := load()
		if err == nil && len(cfg.Accounts) != 1 {
			err = errors.New("account_required")
		}
		if err != nil {
			return operational(err)
		}
		return run(cmd, cfg, cfg.Accounts[0])
	}
}

func addAmazonCommands(root *cobra.Command, load func() (config.Config, error), out io.Writer) {
	parent := &cobra.Command{Use: "amazon", Short: "Manage the self-renewing Amazon login", RunE: func(*cobra.Command, []string) error { return &failure{"usage", 2} }}
	parent.AddCommand(&cobra.Command{
		Use: "login", Short: "Register this service as an Amazon device that renews its own session", Args: cobra.NoArgs,
		RunE: singleAccount(load, func(cmd *cobra.Command, cfg config.Config, account config.Account) error {
			attempt, err := amazonlogin.NewAttempt(account.AmazonRegion)
			if err != nil {
				return operational(err)
			}
			if _, err := fmt.Fprintf(out, loginSteps, attempt.URL()); err != nil {
				return outputError(err)
			}
			pasted, err := bufio.NewReader(io.LimitReader(cmd.InOrStdin(), 64<<10)).ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return operational(errors.New("amazon_login_address_invalid"))
			}
			saved, err := service.CompleteAmazonLogin(cmd.Context(), cfg, account, attempt, pasted)
			if refusal, ok := errors.AsType[*amazonlogin.Refusal](err); ok {
				if _, printErr := fmt.Fprintf(out, "Amazon refused step=%s http=%d reason=%s\n", refusal.Step, refusal.Status, orNone(refusal.Reason)); printErr != nil {
					return outputError(printErr)
				}
			}
			if service.Code(err) == "identity_mismatch" {
				if _, printErr := fmt.Fprintln(out, "That is a different Amazon account from the one already backed up to. The login was not changed."); printErr != nil {
					return outputError(printErr)
				}
			}
			if errors.Is(err, service.ErrDeviceNotRemoved) {
				if _, printErr := fmt.Fprintln(out, "An unused device could not be removed. Remove the older Audible for iPhone entry in your Amazon account."); printErr != nil {
					return outputError(printErr)
				}
			}
			if saved {
				_, printErr := fmt.Fprintln(out, "Amazon Photos accepted the login. The next scheduled cycle uses it.")
				return outputError(printErr)
			}
			return operational(err)
		}),
	}, &cobra.Command{
		Use: "logout", Short: "Remove the registered device and forget its login", Args: cobra.NoArgs,
		RunE: singleAccount(load, func(cmd *cobra.Command, cfg config.Config, account config.Account) error {
			if err := service.AmazonLogout(cmd.Context(), cfg, account); err != nil {
				return operational(err)
			}
			_, err := fmt.Fprintln(out, "Amazon device removed.")
			return outputError(err)
		}),
	})
	root.AddCommand(parent)
}
