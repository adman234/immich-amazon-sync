package cli

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"github.com/thedavidweng/immich-amazon-sync/internal/config"
	"github.com/thedavidweng/immich-amazon-sync/internal/service"
)

func addUncertainCommands(root *cobra.Command, load func() (config.Config, error), out io.Writer, asJSON func() bool) {
	usage := &failure{"usage", 2}
	parent := &cobra.Command{Use: "unconfirmed", Short: "List and resolve uploads Amazon never confirmed", RunE: func(*cobra.Command, []string) error { return usage }}
	accepted := func(count int, action string) error {
		if asJSON() {
			return outputError(json.NewEncoder(out).Encode(map[string]int{"accepted": count}))
		}
		if count == 0 {
			_, err := fmt.Fprintln(out, "Nothing to do.")
			return outputError(err)
		}
		_, err := fmt.Fprintf(out, "%s at the next sync.\n", action)
		return outputError(err)
	}
	parent.AddCommand(&cobra.Command{
		Use: "list", Short: "Show unconfirmed uploads without contacting either remote", Args: cobra.NoArgs,
		RunE: singleAccount(load, func(cmd *cobra.Command, cfg config.Config, account config.Account) error {
			items, err := service.Uncertain(cmd.Context(), cfg, account)
			if err != nil {
				return operational(err)
			}
			if asJSON() {
				return outputError(json.NewEncoder(out).Encode(items))
			}
			for _, item := range items {
				if _, err := fmt.Fprintf(out, "%s name=%q taken=%s bytes=%d last_check=%s resendable=%t\n", item.ID, item.Name,
					item.TakenAt.Format("2006-01-02"), item.Size, item.LastCheck.Format("2006-01-02T15:04:05Z"), item.Resendable); err != nil {
					return outputError(err)
				}
			}
			if len(items) == 0 {
				_, err = fmt.Fprintln(out, "No unconfirmed uploads.")
			}
			return outputError(err)
		}),
	}, &cobra.Command{
		Use: "recheck", Short: "Look for every unconfirmed upload in Amazon again; never uploads", Args: cobra.NoArgs,
		RunE: singleAccount(load, func(_ *cobra.Command, cfg config.Config, account config.Account) error {
			if err := service.RequestRecheck(cfg, account); err != nil {
				return operational(err)
			}
			return accepted(1, "Unconfirmed uploads are looked up again")
		}),
	})
	var all bool
	resend := &cobra.Command{
		Use: "resend [ID...]", Short: "Upload unconfirmed originals again if Amazon still has no copy", Args: cobra.ArbitraryArgs,
	}
	resend.Flags().BoolVar(&all, "all", false, "Resend every upload that unconfirmed list marks resendable")
	resend.RunE = func(cmd *cobra.Command, ids []string) error {
		if all == (len(ids) > 0) {
			return usage
		}
		return singleAccount(load, func(cmd *cobra.Command, cfg config.Config, account config.Account) error {
			count, err := service.RequestResend(cmd.Context(), cfg, account, ids, all)
			if err != nil {
				return operational(err)
			}
			return accepted(count, fmt.Sprintf("%d original(s) are sent again if Amazon has no copy", count))
		})(cmd, ids)
	}
	parent.AddCommand(resend)
	root.AddCommand(parent)
}
