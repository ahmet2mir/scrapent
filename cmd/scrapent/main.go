package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/joho/godotenv"
	"github.com/urfave/cli/v3"

	"github.com/ahmet2mir/scrapent/internal/version"
	"github.com/ahmet2mir/scrapent/pkg/scrapent"
)

func main() {
	logger := log.NewWithOptions(os.Stderr, log.Options{ReportTimestamp: true})

	// The env file must be loaded before the CLI resolves flag defaults from
	// the environment, so --env-file is read from the raw arguments here; it
	// is also declared below so the parser accepts it.
	if envFile := envFileArg(os.Args[1:]); envFile != "" {
		if err := godotenv.Load(envFile); err != nil {
			logger.Fatal("Loading env file", "path", envFile, "err", err)
		}
	} else {
		_ = godotenv.Load()
	}

	cmd := &cli.Command{
		Name:    version.ProgName,
		Usage:   "Archive blog posts and images from an ENT (entcore) space",
		Version: version.Version,
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "env-file",
				Usage:   "path of the .env file to load (default: ./.env if present)",
				Sources: cli.EnvVars("SCRAPENT_ENV_FILE"),
			},
		},
		Commands: []*cli.Command{
			{
				Name:  "blog",
				Usage: "list or download blogs",
				Commands: []*cli.Command{
					{
						Name:  "list",
						Usage: "list available blogs",
						Flags: append(authFlags(), &cli.StringFlag{
							Name:    "format",
							Aliases: []string{"f"},
							Usage:   "output format: terminal or json",
							Value:   "terminal",
						}),
						Action: blogList(logger),
					},
					{
						Name:  "get",
						Usage: "download one or more blogs",
						Flags: append(authFlags(),
							&cli.StringSliceFlag{
								Name:     "id",
								Usage:    "blog to download as name:id (repeatable); a bare id is used as its own name",
								Required: true,
								Sources:  cli.EnvVars("SCRAPENT_BLOG_IDS"),
							},
							blogDirFlag(),
							&cli.BoolFlag{Name: "force-articles", Usage: "re-download article content even if present"},
							&cli.BoolFlag{Name: "skip-articles", Usage: "never download article content"},
							&cli.BoolFlag{Name: "force-images", Usage: "re-download images even if present"},
							&cli.BoolFlag{Name: "skip-images", Usage: "never download images"},
							&cli.BoolFlag{Name: "force-pdf", Usage: "regenerate PDFs even if present"},
							&cli.BoolFlag{Name: "skip-pdf", Usage: "never generate or merge PDFs"},
						),
						Action: blogGet(logger),
					},
					{
						Name:  "generate",
						Usage: "regenerate PDFs from a local data directory (no authentication)",
						Flags: []cli.Flag{
							blogDirFlag(),
							&cli.StringSliceFlag{
								Name:  "name",
								Usage: "only regenerate these blog directory names (default: all under --blog-dir)",
							},
							&cli.BoolFlag{Name: "force", Usage: "regenerate article PDFs even if present"},
							&cli.BoolFlag{Name: "legacy", Usage: "convert legacy content.json files on the fly"},
						},
						Action: blogGenerate(logger),
					},
					{
						Name:      "migrate",
						Usage:     "convert a legacy content.json to the current format",
						ArgsUsage: "<content.json>",
						Flags: []cli.Flag{
							&cli.BoolFlag{
								Name:    "in-place",
								Aliases: []string{"i"},
								Usage:   "rewrite the file in place instead of printing to stdout",
							},
						},
						Action: migrate,
					},
				},
			},
		},
	}

	if err := cmd.Run(context.Background(), os.Args); err != nil {
		logger.Fatal(err)
	}
}

// envFileArg returns the value of --env-file (or -env-file) found anywhere in
// args, falling back to SCRAPENT_ENV_FILE, or "" when neither is set.
func envFileArg(args []string) string {
	for i, a := range args {
		if a == "--" {
			break
		}
		for _, name := range []string{"--env-file", "-env-file"} {
			if a == name && i+1 < len(args) {
				return args[i+1]
			}
			if v, ok := strings.CutPrefix(a, name+"="); ok {
				return v
			}
		}
	}
	return os.Getenv("SCRAPENT_ENV_FILE")
}

// authFlags are the ENT credentials, shared by the commands that need to
// authenticate (blog list and blog get).
func authFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:    "login",
			Usage:   "ENT or ÉduConnect account login",
			Sources: cli.EnvVars("SCRAPENT_LOGIN"),
		},
		&cli.StringFlag{
			Name:    "password",
			Usage:   "ENT or ÉduConnect account password",
			Sources: cli.EnvVars("SCRAPENT_PASSWORD"),
		},
		&cli.StringFlag{
			Name:    "domain",
			Usage:   "ENT domain, e.g. ent-ecoles.ac-reims.fr",
			Sources: cli.EnvVars("SCRAPENT_DOMAIN"),
		},
		&cli.StringFlag{
			Name:    "auth",
			Usage:   "authentication method: ent (local ENT account) or educonnect (parents / pupils)",
			Value:   scrapent.AuthENT,
			Sources: cli.EnvVars("SCRAPENT_AUTH"),
		},
		&cli.StringFlag{
			Name:    "educonnect-url",
			Usage:   "ÉduConnect entry point (default: discovered from the ENT login page)",
			Sources: cli.EnvVars("SCRAPENT_EDUCONNECT_URL"),
		},
		&cli.StringFlag{
			Name:    "session",
			Usage:   "oneSessionId cookie value copied from a logged-in browser (skips login)",
			Sources: cli.EnvVars("SCRAPENT_SESSION"),
		},
		&cli.StringFlag{
			Name:    "session-file",
			Usage:   "file caching the session between runs (default: user cache dir; \"-\" disables)",
			Sources: cli.EnvVars("SCRAPENT_SESSION_FILE"),
		},
	}
}

// blogDirFlag is the per-command directory blogs are stored in and read from.
func blogDirFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    "blog-dir",
		Aliases: []string{"d"},
		Usage:   "directory to store and read blogs from",
		Value:   "dist",
		Sources: cli.EnvVars("SCRAPENT_BLOG_DIR"),
	}
}

func newClient(cmd *cli.Command, logger *log.Logger) (*scrapent.Client, error) {
	domain := cmd.String("domain")
	if domain == "" {
		return nil, fmt.Errorf("--domain is required (or SCRAPENT_DOMAIN)")
	}
	sessionFile := cmd.String("session-file")
	switch sessionFile {
	case "":
		sessionFile = scrapent.DefaultSessionFile(domain)
	case "-":
		sessionFile = ""
	}
	return scrapent.NewClient(scrapent.AuthOptions{
		Domain:        domain,
		Method:        cmd.String("auth"),
		Login:         cmd.String("login"),
		Password:      cmd.String("password"),
		EduConnectURL: cmd.String("educonnect-url"),
		Session:       cmd.String("session"),
		SessionFile:   sessionFile,
	}, logger)
}

func blogGenerate(logger *log.Logger) cli.ActionFunc {
	return func(_ context.Context, cmd *cli.Command) error {
		return scrapent.GeneratePDFs(cmd.String("blog-dir"), cmd.StringSlice("name"), cmd.Bool("force"), cmd.Bool("legacy"), logger)
	}
}

func migrate(_ context.Context, cmd *cli.Command) error {
	if cmd.Args().Len() != 1 {
		return fmt.Errorf("usage: %s migrate [--in-place] <content.json>", version.ProgName)
	}
	path := cmd.Args().First()

	data, err := os.ReadFile(path) // #nosec G304 G703 -- path is the user-provided file to migrate
	if err != nil {
		return err
	}

	post, err := scrapent.MigrateLegacy(data)
	if err != nil {
		return err
	}

	out, err := json.MarshalIndent(post, "", "    ")
	if err != nil {
		return err
	}

	if cmd.Bool("in-place") {
		// #nosec G304 G703 -- path is the user-provided file to migrate in place (like sed -i)
		return os.WriteFile(path, append(out, '\n'), 0600)
	}

	fmt.Println(string(out))
	return nil
}

func blogList(logger *log.Logger) cli.ActionFunc {
	return func(_ context.Context, cmd *cli.Command) error {
		client, err := newClient(cmd, logger)
		if err != nil {
			return err
		}

		blogs, err := client.ListBlogs()
		if err != nil {
			return err
		}

		switch cmd.String("format") {
		case "json":
			return printBlogsJSON(blogs)
		case "terminal", "":
			printBlogsTerminal(blogs)
			return nil
		default:
			return fmt.Errorf("unknown format %q (want terminal or json)", cmd.String("format"))
		}
	}
}

func blogGet(logger *log.Logger) cli.ActionFunc {
	return func(_ context.Context, cmd *cli.Command) error {
		blogs := map[string]string{}
		for _, entry := range cmd.StringSlice("id") {
			name, id, ok := strings.Cut(strings.TrimSpace(entry), ":")
			if !ok {
				// No ':' separator: the value is a bare id, used as-is as its
				// own folder name.
				id = name
			}
			name = strings.TrimSpace(name)
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			blogs[name] = id
		}
		if len(blogs) == 0 {
			return fmt.Errorf("no valid --id provided")
		}

		client, err := newClient(cmd, logger)
		if err != nil {
			return err
		}

		opts := scrapent.Options{
			ForceArticles: cmd.Bool("force-articles"),
			SkipArticles:  cmd.Bool("skip-articles"),
			ForceImages:   cmd.Bool("force-images"),
			SkipImages:    cmd.Bool("skip-images"),
			ForcePDF:      cmd.Bool("force-pdf"),
			SkipPDF:       cmd.Bool("skip-pdf"),
		}

		return client.Scrape(blogs, cmd.String("blog-dir"), opts)
	}
}
