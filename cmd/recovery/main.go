// Command recovery is for the time between restoring the databases and the attachments from backups and starting the
// services again (docs/backup-and-restore.md).
//
//	recovery check                           compare the database with the attachments, OpenFGA and the master keys
//	recovery check --attachment-prefix p/    the same, for attachments that are still in the bucket of the backup
//	recovery rebuild                         prepare for going on from an earlier state: have what does not match the
//	                                         database derived again (permissions that are missing in OpenFGA, and the
//	                                         search indexes, which are deleted), and skip the numbers of lost changes
//	recovery rotate-keys --scope all         transactional zero-downtime re-encryption from *_PREVIOUS to current KEKs
//
// Run both after every restore.
// Both print JSON. check exits with 1 if there are problems. What the configuration does not name is not checked; the
// output lists it under "unchecked".
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/recovery"
	"github.com/acme/ontology/internal/search"
)

const service = "recovery"

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error(service, "err", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || (args[0] != "check" && args[0] != "rebuild" && args[0] != "rotate-keys") {
		return errors.New("usage: recovery check [--attachment-prefix PREFIX] | recovery rebuild | recovery rotate-keys [--scope iam|secrets|all] [--dry-run]")
	}
	flags := flag.NewFlagSet(args[0], flag.ExitOnError)
	cfgPath := config.Flag(flags)
	prefix := ""
	rotScope := "all"
	rotDryRun := false
	if args[0] == "check" {
		flags.StringVar(&prefix, "attachment-prefix", "", "where the attachments begin in the bucket; attachments/ in a backup")
	}
	if args[0] == "rotate-keys" {
		flags.StringVar(&rotScope, "scope", "all", "master key scope to re-encrypt: iam, secrets, or all")
		flags.BoolVar(&rotDryRun, "dry-run", false, "inspect legacy-encrypted row counts without modifying rows")
	}
	_ = flags.Parse(args[1:])
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil))) // the result goes to stdout
	config.MustLoad(service, *cfgPath)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dsn := os.Getenv("ONTO_DB_DSN")
	if dsn == "" {
		return errors.New("ONTO_DB_DSN is required")
	}
	pool, err := obs.NewPool(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	kmsWrapper, err := crypto.NewKMSFromEnv()
	if err != nil {
		return err
	}
	fallbackKMS, err := crypto.NewFallbackKMSFromEnv()
	if err != nil {
		return err
	}
	p := &recovery.Platform{
		DB:                       pool,
		Attachments:              attachment.S3FromEnv(),
		AttachmentPrefix:         prefix,
		IAMMasterKey:             os.Getenv("ONTO_IAM_MASTER_KEY"),
		IAMMasterKeyPrevious:     os.Getenv("ONTO_IAM_MASTER_KEY_PREVIOUS"),
		SecretsMasterKey:         os.Getenv("ONTO_SECRETS_MASTER_KEY"),
		SecretsMasterKeyPrevious: os.Getenv("ONTO_SECRETS_MASTER_KEY_PREVIOUS"),
		CryptoProfile:            crypto.CurrentProfile(),
		KMS:                      kmsWrapper,
		FallbackKMS:              fallbackKMS,
	}
	if url, store := os.Getenv("ONTO_FGA_URL"), os.Getenv("ONTO_FGA_STORE_ID"); url != "" && store != "" {
		p.FGA = authz.NewOpenFGA(url, store, os.Getenv("ONTO_FGA_MODEL_ID"))
	}
	if url := os.Getenv("ONTO_SEARCH_URL"); url != "" {
		p.Search = &search.Client{URL: url, Username: os.Getenv("ONTO_SEARCH_USERNAME"), Password: os.Getenv("ONTO_SEARCH_PASSWORD"),
			InsecureSkipVerify: os.Getenv("ONTO_SEARCH_INSECURE_SKIP_VERIFY") == "true"}
	}

	if args[0] == "rotate-keys" {
		rep, err := p.RotateKeys(ctx, recovery.RotateKeysOptions{Scope: rotScope, DryRun: rotDryRun, Actor: "recovery-cli"})
		if rep != nil {
			err = errors.Join(err, printJSON(rep))
		}
		return err
	}
	if args[0] == "rebuild" {
		done, err := p.Rebuild(ctx)
		if done != nil {
			err = errors.Join(err, printJSON(done))
		}
		return err
	}
	report, err := p.Check(ctx)
	if err != nil {
		return err
	}
	if err := printJSON(report); err != nil {
		return err
	}
	if len(report.Problems) > 0 {
		return errors.New("the platform is not ready: see problems")
	}
	return nil
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
