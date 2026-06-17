package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/spf13/cobra"

	"github.com/robertherbst/recall/internal/recall"
	"github.com/robertherbst/recall/internal/tui"
)

type options struct {
	dbPath    string
	claudeDir string
	codexDir  string
}

func NewRootCmd() *cobra.Command {
	opts := options{dbPath: recall.DefaultDBPath()}
	cmd := &cobra.Command{
		Use:   "recall",
		Short: "Recall - local-first coding session history search",
		Long: `Recall imports local Claude Code and Codex JSONL transcripts into SQLite
and provides CLI and Bubble Tea TUI search over sessions, files, commands,
tool calls, and surrounding context.

Run with no subcommand to open the interactive shell.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			return tui.RunShell(ctx, storeFrom(opts), rootFrom(opts), opts.codexDir, cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
	cmd.PersistentFlags().StringVar(&opts.dbPath, "db", opts.dbPath, "SQLite database path")
	cmd.PersistentFlags().StringVar(&opts.claudeDir, "claude-dir", "", "Claude config directory; defaults to CLAUDE_CONFIG_DIR or ~/.claude")
	cmd.PersistentFlags().StringVar(&opts.codexDir, "codex-dir", "", "Codex config directory; defaults to CODEX_HOME or ~/.codex")
	cmd.AddCommand(newDoctorCmd(&opts))
	cmd.AddCommand(newImportCmd(&opts))
	cmd.AddCommand(newMoveCmd(&opts))
	cmd.AddCommand(newBriefCmd(&opts))
	cmd.AddCommand(newContextCmd(&opts))
	cmd.AddCommand(newAgentCmd(&opts))
	cmd.AddCommand(newTeleportCmd(&opts))
	cmd.AddCommand(newRescueCmd(&opts))
	cmd.AddCommand(newKeyCmd())
	cmd.AddCommand(newSessionsCmd(&opts))
	cmd.AddCommand(newCommandsCmd(&opts))
	cmd.AddCommand(newFailuresCmd(&opts))
	cmd.AddCommand(newFilesCmd(&opts))
	cmd.AddCommand(newSearchCmd(&opts))
	cmd.AddCommand(newShowCmd(&opts))
	cmd.AddCommand(newSyncCmd(&opts))
	cmd.AddCommand(newServerCmd(&opts))
	cmd.AddCommand(newDaemonCmd(&opts))
	cmd.AddCommand(newHookCmd(&opts))
	return cmd
}

func Execute() error {
	return NewRootCmd().Execute()
}

func newDoctorCmd(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Show local health and ingest status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return writeDoctor(cmd.Context(), cmd.OutOrStdout(), storeFrom(*opts), *opts)
		},
	}
}

func newImportCmd(opts *options) *cobra.Command {
	var all bool
	var paths []string
	var source string
	importOpts := recall.DefaultImportOptions()
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Import Claude or Codex JSONL transcripts",
		RunE: func(cmd *cobra.Command, args []string) error {
			targets, err := importTargets(*opts, source)
			if err != nil {
				return err
			}
			results, err := runImports(cmd.Context(), storeFrom(*opts), targets, paths, importOpts)
			if err != nil {
				return err
			}
			writeImportResults(cmd.OutOrStdout(), results, "")
			if errors := importErrorCount(results); errors > 0 {
				return fmt.Errorf("import completed with %d errors", errors)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "import every transcript")
	cmd.Flags().StringVar(&source, "source", "claude", "transcript source: claude, codex, or both")
	cmd.Flags().StringArrayVar(&paths, "path", nil, "import one transcript path; can be repeated")
	cmd.Flags().IntVar(&importOpts.Workers, "workers", importOpts.Workers, "parallel transcript parse workers")
	cmd.Flags().IntVar(&importOpts.BatchSize, "batch-size", importOpts.BatchSize, "files per SQLite write transaction")
	return cmd
}

func newMoveCmd(opts *options) *cobra.Command {
	var dryRun bool
	var indexOnly bool
	var codexState bool
	var jsonOut bool
	cmd := &cobra.Command{
		Use:     "move OLD_PATH NEW_PATH",
		Aliases: []string{"rename"},
		Short:   "Move a project path in Recall and local transcript indexes",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			stats, err := storeFrom(*opts).MoveProject(cmd.Context(), recall.ProjectMoveOptions{
				OldPath:          args[0],
				NewPath:          args[1],
				ClaudeDir:        opts.claudeDir,
				CodexDir:         opts.codexDir,
				DryRun:           dryRun,
				IndexOnly:        indexOnly,
				UpdateCodexState: codexState,
			})
			if err != nil {
				return err
			}
			if jsonOut {
				return writeJSON(cmd.OutOrStdout(), stats)
			}
			fmt.Fprintln(cmd.OutOrStdout(), stats.String())
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what would change without writing")
	cmd.Flags().BoolVar(&indexOnly, "index-only", false, "update Recall's SQLite index without moving Claude transcript directories or Codex state")
	cmd.Flags().BoolVar(&codexState, "codex-state", true, "rewrite matching Codex state cwd values")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "write JSON output")
	return cmd
}

func newBriefCmd(opts *options) *cobra.Command {
	return newPackCmd(opts, "brief [TOPIC]", "Build a bounded evidence pack for agents", "brief")
}

func newContextCmd(opts *options) *cobra.Command {
	var topic string
	var cwd string
	var budget string
	var format string
	var limit int
	var scopes []string
	cmd := &cobra.Command{
		Use:   "context SESSION",
		Short: "Build an agent context pack for a selected session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cwd == "" {
				workingDir, err := os.Getwd()
				if err != nil {
					return err
				}
				cwd = workingDir
			}
			pack, err := recall.NewSearchEngine(storeFrom(*opts)).BuildEvidencePack(cmd.Context(), recall.PackOptions{
				Intent:     "context",
				Topic:      topic,
				SessionID:  args[0],
				CWD:        cwd,
				Budget:     budget,
				ScopePaths: scopes,
				Limit:      limit,
			})
			if err != nil {
				return err
			}
			return writeEvidencePack(cmd.OutOrStdout(), pack, format)
		},
	}
	cmd.Flags().StringVar(&topic, "topic", "", "optional topic text to focus the selected session")
	cmd.Flags().StringVar(&cwd, "cwd", "", "current working directory to record in the pack; defaults to the process cwd")
	cmd.Flags().StringVar(&budget, "budget", "brief", "pack budget tier: tiny, brief, standard, or deep")
	cmd.Flags().StringVar(&format, "format", "agent-md", "output format: agent-md, md, markdown, or json")
	cmd.Flags().IntVar(&limit, "limit", 0, "maximum evidence items; defaults from budget")
	cmd.Flags().StringArrayVar(&scopes, "scope", nil, "path scope to include; can be repeated")
	return cmd
}

func newAgentCmd(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Agent-facing evidence pack commands",
	}
	cmd.AddCommand(newPackCmd(opts, "bootstrap [TOPIC]", "Build an agent bootstrap evidence pack", "bootstrap"))
	return cmd
}

func newTeleportCmd(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "teleport",
		Short: "Build and validate cross-machine continuation capsules",
	}
	cmd.AddCommand(newTeleportPackCmd(opts))
	cmd.AddCommand(newTeleportResumeCmd())
	cmd.AddCommand(newTeleportHereCmd(opts))
	return cmd
}

func newRescueCmd(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rescue",
		Short: "Create additive Claude-visible rescue forks",
	}
	cmd.AddCommand(newRescueSessionsCmd(opts))
	cmd.AddCommand(newRescuePlanCmd(opts))
	cmd.AddCommand(newRescueForkCmd(opts))
	return cmd
}

func newRescueSessionsCmd(opts *options) *cobra.Command {
	var limit int
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "sessions",
		Short: "List sessions ranked by estimated context risk",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			sessions, err := recall.NewSearchEngine(storeFrom(*opts)).ListRescueSessions(cmd.Context(), limit)
			if err != nil {
				return err
			}
			if jsonOut {
				return writeJSON(cmd.OutOrStdout(), sessions)
			}
			writeRescueSessions(cmd.OutOrStdout(), sessions)
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "maximum sessions")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "write JSON output")
	return cmd
}

func newRescuePlanCmd(opts *options) *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "plan SESSION",
		Short: "Build an event-level rescue plan for a session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			plan, err := recall.NewSearchEngine(storeFrom(*opts)).BuildRescuePlan(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if jsonOut {
				return writeJSON(cmd.OutOrStdout(), plan)
			}
			writeRescuePlan(cmd.OutOrStdout(), plan)
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "write JSON output")
	return cmd
}

func newRescueForkCmd(opts *options) *cobra.Command {
	var excludes []string
	var title string
	var outDir string
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "fork SESSION",
		Short: "Create an additive Claude-visible fork with selected events excluded",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			manifest, err := recall.NewSearchEngine(storeFrom(*opts)).ForkRescueSession(cmd.Context(), recall.RescueForkOptions{
				SessionID: args[0],
				Excludes:  excludes,
				Title:     title,
				OutputDir: outDir,
			})
			if err != nil {
				return err
			}
			if jsonOut {
				return writeJSON(cmd.OutOrStdout(), manifest)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "fork=%s\n", manifest.ForkSessionID)
			fmt.Fprintf(cmd.OutOrStdout(), "path=%s\n", manifest.ForkPath)
			fmt.Fprintf(cmd.OutOrStdout(), "manifest=%s\n", manifest.ManifestPath)
			fmt.Fprintf(cmd.OutOrStdout(), "excluded=%d saved_tokens=%d\n", manifest.EventsExcluded, manifest.EstimatedSaved)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&excludes, "exclude", nil, "event seq or range to omit from the fork; examples: 12, event:12, 12-18")
	cmd.Flags().StringVar(&title, "title", "", "title for the rescue fork in Claude resume list")
	cmd.Flags().StringVar(&outDir, "out", "", "directory for the rescue manifest; defaults under the session project .recall/rescue")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "write JSON output")
	return cmd
}

func newTeleportPackCmd(opts *options) *cobra.Command {
	var topic string
	var cwd string
	var budget string
	var format string
	var limit int
	var scopes []string
	cmd := &cobra.Command{
		Use:     "pack SESSION",
		Aliases: []string{"capture"},
		Short:   "Build a teleport capsule for an explicitly selected session",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resolvedTopic := strings.TrimSpace(topic)
			if cwd == "" {
				workingDir, err := os.Getwd()
				if err != nil {
					return err
				}
				cwd = workingDir
			}
			pack, err := recall.NewSearchEngine(storeFrom(*opts)).BuildTeleportPack(cmd.Context(), recall.TeleportOptions{
				Topic:      resolvedTopic,
				SessionID:  args[0],
				CWD:        cwd,
				Budget:     budget,
				ScopePaths: scopes,
				Limit:      limit,
			})
			if err != nil {
				return err
			}
			return writeTeleportPack(cmd.OutOrStdout(), pack, format)
		},
	}
	cmd.Flags().StringVar(&topic, "topic", "", "topic or task label; search filters should come from the selected session")
	cmd.Flags().StringVar(&cwd, "cwd", "", "source working directory to record; defaults to the process cwd")
	cmd.Flags().StringVar(&budget, "budget", "brief", "pack budget tier: tiny, brief, standard, or deep")
	cmd.Flags().StringVar(&format, "format", "json", "output format: json, md, markdown, or agent-md")
	cmd.Flags().IntVar(&limit, "limit", 0, "maximum evidence items; defaults from budget")
	cmd.Flags().StringArrayVar(&scopes, "scope", nil, "path scope to include; can be repeated")
	return cmd
}

func newTeleportResumeCmd() *cobra.Command {
	var cwd string
	var format string
	cmd := &cobra.Command{
		Use:     "resume PACK_FILE",
		Aliases: []string{"receive", "land"},
		Short:   "Validate a teleport capsule against this machine",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pack, err := readTeleportPack(cmd.InOrStdin(), args[0])
			if err != nil {
				return err
			}
			if cwd == "" {
				workingDir, err := os.Getwd()
				if err != nil {
					return err
				}
				cwd = workingDir
			}
			report := recall.ValidateTeleportPack(cmd.Context(), pack, cwd)
			return writeTeleportResume(cmd.OutOrStdout(), pack, report, format)
		},
	}
	cmd.Flags().StringVar(&cwd, "cwd", "", "target working directory to validate; defaults to the process cwd")
	cmd.Flags().StringVar(&format, "format", "agent-md", "output format: agent-md, md, markdown, or json")
	return cmd
}

func newTeleportHereCmd(opts *options) *cobra.Command {
	var topic string
	var cwd string
	var budget string
	var format string
	var limit int
	var scopes []string
	cmd := &cobra.Command{
		Use:     "here SESSION",
		Aliases: []string{"continue", "bootstrap"},
		Short:   "Prepare a selected session continuation for this machine",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resolvedTopic := strings.TrimSpace(topic)
			if cwd == "" {
				workingDir, err := os.Getwd()
				if err != nil {
					return err
				}
				cwd = workingDir
			}
			pack, err := recall.NewSearchEngine(storeFrom(*opts)).BuildTeleportPack(cmd.Context(), recall.TeleportOptions{
				Topic:      resolvedTopic,
				SessionID:  args[0],
				CWD:        cwd,
				Budget:     budget,
				ScopePaths: scopes,
				Limit:      limit,
			})
			if err != nil {
				return err
			}
			report := recall.ValidateTeleportPack(cmd.Context(), pack, cwd)
			return writeTeleportResume(cmd.OutOrStdout(), pack, report, format)
		},
	}
	cmd.Flags().StringVar(&topic, "topic", "", "topic or task label; search filters should come from the selected session")
	cmd.Flags().StringVar(&cwd, "cwd", "", "target working directory to validate; defaults to the process cwd")
	cmd.Flags().StringVar(&budget, "budget", "brief", "pack budget tier: tiny, brief, standard, or deep")
	cmd.Flags().StringVar(&format, "format", "agent-md", "output format: agent-md, md, markdown, or json")
	cmd.Flags().IntVar(&limit, "limit", 0, "maximum evidence items; defaults from budget")
	cmd.Flags().StringArrayVar(&scopes, "scope", nil, "path scope to include; can be repeated")
	return cmd
}

func newPackCmd(opts *options, use, short, intent string) *cobra.Command {
	var topic string
	var cwd string
	var budget string
	var format string
	var limit int
	var scopes []string
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resolvedTopic := strings.TrimSpace(topic)
			if resolvedTopic == "" {
				resolvedTopic = strings.Join(args, " ")
			}
			if cwd == "" {
				workingDir, err := os.Getwd()
				if err != nil {
					return err
				}
				cwd = workingDir
			}
			pack, err := recall.NewSearchEngine(storeFrom(*opts)).BuildEvidencePack(cmd.Context(), recall.PackOptions{
				Intent:     intent,
				Topic:      resolvedTopic,
				CWD:        cwd,
				Budget:     budget,
				ScopePaths: scopes,
				Limit:      limit,
			})
			if err != nil {
				return err
			}
			return writeEvidencePack(cmd.OutOrStdout(), pack, format)
		},
	}
	cmd.Flags().StringVar(&topic, "topic", "", "topic or task text to retrieve evidence for")
	cmd.Flags().StringVar(&cwd, "cwd", "", "current working directory to record in the pack; defaults to the process cwd")
	cmd.Flags().StringVar(&budget, "budget", "brief", "pack budget tier: tiny, brief, standard, or deep")
	cmd.Flags().StringVar(&format, "format", "md", "output format: md, json, or agent-md")
	cmd.Flags().IntVar(&limit, "limit", 0, "maximum evidence items; defaults from budget")
	cmd.Flags().StringArrayVar(&scopes, "scope", nil, "path scope to include; can be repeated")
	return cmd
}

func newSearchCmd(opts *options) *cobra.Command {
	var limit int
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "search QUERY",
		Short: "Search imported transcripts",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			results, err := recall.NewSearchEngine(storeFrom(*opts)).Search(cmd.Context(), strings.Join(args, " "), limit)
			if err != nil {
				return err
			}
			if jsonOut {
				return writeSearchResultsJSON(cmd.OutOrStdout(), results)
			}
			writeSearchResults(cmd.OutOrStdout(), results)
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 10, "maximum results")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "write selection-ready JSON output")
	return cmd
}

func newSessionsCmd(opts *options) *cobra.Command {
	var limit int
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "sessions [QUERY]",
		Short: "List recent agent sessions",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			sessions, err := recall.NewSearchEngine(storeFrom(*opts)).ListSessions(cmd.Context(), strings.Join(args, " "), limit)
			if err != nil {
				return err
			}
			if jsonOut {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(sessions)
			}
			writeSessionSummaries(cmd.OutOrStdout(), sessions)
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "maximum sessions")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "write JSON output")
	return cmd
}

func newCommandsCmd(opts *options) *cobra.Command {
	var limit int
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "commands [QUERY]",
		Short: "Search recorded shell commands",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			results, err := recall.NewSearchEngine(storeFrom(*opts)).SearchCommands(cmd.Context(), strings.Join(args, " "), limit)
			if err != nil {
				return err
			}
			if jsonOut {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(results)
			}
			writeCommandResults(cmd.OutOrStdout(), results)
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "maximum commands")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "write JSON output")
	return cmd
}

func newFailuresCmd(opts *options) *cobra.Command {
	var limit int
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "failures [QUERY]",
		Short: "Search failed shell commands",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			results, err := recall.NewSearchEngine(storeFrom(*opts)).SearchFailures(cmd.Context(), strings.Join(args, " "), limit)
			if err != nil {
				return err
			}
			if jsonOut {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(results)
			}
			writeFailureResults(cmd.OutOrStdout(), results)
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "maximum failures")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "write JSON output")
	return cmd
}

func newFilesCmd(opts *options) *cobra.Command {
	var limit int
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "files [QUERY]",
		Short: "Search file-centric agent history",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			results, err := recall.NewSearchEngine(storeFrom(*opts)).SearchFiles(cmd.Context(), strings.Join(args, " "), limit)
			if err != nil {
				return err
			}
			if jsonOut {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(results)
			}
			writeFileResults(cmd.OutOrStdout(), results)
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "maximum files")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "write JSON output")
	return cmd
}

func newShowCmd(opts *options) *cobra.Command {
	var around string
	var contextEvents int
	var full bool
	cmd := &cobra.Command{
		Use:   "show SESSION",
		Short: "Show session timeline context",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			session, events, err := recall.NewSearchEngine(storeFrom(*opts)).ShowSession(cmd.Context(), args[0], around, contextEvents, full)
			if err != nil {
				return err
			}
			writeSession(cmd.OutOrStdout(), session, events)
			return nil
		},
	}
	cmd.Flags().StringVar(&around, "around", "", "chunk id, event id, or unique prefix")
	cmd.Flags().IntVar(&contextEvents, "context", 8, "events before and after")
	cmd.Flags().BoolVar(&full, "full", false, "print full event text")
	return cmd
}

func newDaemonCmd(opts *options) *cobra.Command {
	var interval float64
	var once bool
	var source string
	var syncServer string
	var syncToken string
	var syncKey string
	var syncKeyPath string
	var allowInsecureHTTP bool
	importOpts := recall.DefaultImportOptions()
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Poll for transcript changes and optionally sync",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			targets, err := importTargets(*opts, source)
			if err != nil {
				return err
			}
			var key []byte
			if syncServer != "" {
				key, _, err = resolveSyncKey(syncKey, syncKeyPath)
				if err != nil {
					return err
				}
			}
			for {
				results, err := runImports(cmd.Context(), storeFrom(*opts), targets, nil, importOpts)
				if err != nil {
					return err
				}
				writeImportResults(cmd.OutOrStdout(), results, time.Now().Format(time.RFC3339)+" ")
				if syncServer != "" {
					client := recall.NewSyncClient(storeFrom(*opts), syncServer, syncToken)
					client.SyncKey = key
					client.SyncKeyPath = syncKeyPath
					client.AllowInsecureHTTP = allowInsecureHTTP
					syncStats, err := client.Sync(cmd.Context())
					if err != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "sync error: %v\n", err)
					} else {
						fmt.Fprintf(cmd.OutOrStdout(), "%s sync built=%d uploaded=%d downloaded=%d applied=%d\n",
							time.Now().Format(time.RFC3339),
							syncStats.Built.RecordsCreated,
							syncStats.Uploaded,
							syncStats.Downloaded,
							syncStats.Applied,
						)
					}
				}
				if once {
					if errors := importErrorCount(results); errors > 0 {
						return fmt.Errorf("import completed with %d errors", errors)
					}
					return nil
				}
				time.Sleep(time.Duration(interval * float64(time.Second)))
			}
		},
	}
	cmd.Flags().Float64Var(&interval, "interval", 10, "polling interval seconds")
	cmd.Flags().BoolVar(&once, "once", false, "run one import pass and exit")
	cmd.Flags().StringVar(&source, "source", "both", "transcript source: claude, codex, or both")
	cmd.Flags().IntVar(&importOpts.Workers, "workers", importOpts.Workers, "parallel transcript parse workers")
	cmd.Flags().IntVar(&importOpts.BatchSize, "batch-size", importOpts.BatchSize, "files per SQLite write transaction")
	cmd.Flags().StringVar(&syncServer, "sync-server", "", "sync server URL to push/pull after each import pass")
	cmd.Flags().StringVar(&syncToken, "sync-token", envFirst("RECALL_SYNC_TOKEN", "RECLAUDE_SYNC_TOKEN", "CLAUDE_RECALL_SYNC_TOKEN"), "sync auth token; defaults to RECALL_SYNC_TOKEN or legacy RECLAUDE_SYNC_TOKEN/CLAUDE_RECALL_SYNC_TOKEN")
	cmd.Flags().StringVar(&syncKey, "sync-key", envFirst("RECALL_SYNC_KEY", "RECLAUDE_SYNC_KEY", "CLAUDE_RECALL_SYNC_KEY"), "base64 sync encryption key; defaults to RECALL_SYNC_KEY or legacy RECLAUDE_SYNC_KEY/CLAUDE_RECALL_SYNC_KEY")
	cmd.Flags().StringVar(&syncKeyPath, "sync-key-path", recall.DefaultSyncKeyPath(), "local sync encryption key path")
	cmd.Flags().BoolVar(&allowInsecureHTTP, "allow-insecure-http", false, "allow syncing to non-loopback http:// endpoints")
	return cmd
}

func newSyncCmd(opts *options) *cobra.Command {
	var server string
	var token string
	var syncKey string
	var syncKeyPath string
	var allowInsecureHTTP bool
	var pageSize int
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Synchronize local recall records with a sync server",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(server) == "" {
				return fmt.Errorf("--server is required")
			}
			key, _, err := resolveSyncKey(syncKey, syncKeyPath)
			if err != nil {
				return err
			}
			client := recall.NewSyncClient(storeFrom(*opts), server, token)
			client.SyncKey = key
			client.SyncKeyPath = syncKeyPath
			client.AllowInsecureHTTP = allowInsecureHTTP
			client.PageSize = pageSize
			stats, err := client.Sync(cmd.Context())
			if err != nil {
				return err
			}
			fmt.Fprintf(
				cmd.OutOrStdout(),
				"built=%d sessions=%d events=%d uploaded=%d downloaded=%d applied=%d device=%s\n",
				stats.Built.RecordsCreated,
				stats.Built.SessionsCreated,
				stats.Built.EventsCreated,
				stats.Uploaded,
				stats.Downloaded,
				stats.Applied,
				stats.Built.DeviceID,
			)
			return nil
		},
	}
	cmd.Flags().StringVar(&server, "server", envFirst("RECALL_SYNC_SERVER", "RECLAUDE_SYNC_SERVER", "CLAUDE_RECALL_SYNC_SERVER"), "sync server URL; defaults to RECALL_SYNC_SERVER or legacy RECLAUDE_SYNC_SERVER/CLAUDE_RECALL_SYNC_SERVER")
	cmd.Flags().StringVar(&token, "token", envFirst("RECALL_SYNC_TOKEN", "RECLAUDE_SYNC_TOKEN", "CLAUDE_RECALL_SYNC_TOKEN"), "sync auth token; defaults to RECALL_SYNC_TOKEN or legacy RECLAUDE_SYNC_TOKEN/CLAUDE_RECALL_SYNC_TOKEN")
	cmd.Flags().StringVar(&syncKey, "key", envFirst("RECALL_SYNC_KEY", "RECLAUDE_SYNC_KEY", "CLAUDE_RECALL_SYNC_KEY"), "base64 sync encryption key; defaults to RECALL_SYNC_KEY or legacy RECLAUDE_SYNC_KEY/CLAUDE_RECALL_SYNC_KEY")
	cmd.Flags().StringVar(&syncKeyPath, "key-path", recall.DefaultSyncKeyPath(), "local sync encryption key path")
	cmd.Flags().BoolVar(&allowInsecureHTTP, "allow-insecure-http", false, "allow syncing to non-loopback http:// endpoints")
	cmd.Flags().IntVar(&pageSize, "page-size", 100, "records per upload/download page")
	return cmd
}

func newKeyCmd() *cobra.Command {
	var keyPath string
	cmd := &cobra.Command{
		Use:   "key",
		Short: "Print or create the local sync encryption key",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, encoded, err := recall.LoadOrCreateSyncKey(keyPath)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), encoded)
			return nil
		},
	}
	cmd.Flags().StringVar(&keyPath, "key-path", recall.DefaultSyncKeyPath(), "local sync encryption key path")
	return cmd
}

func newServerCmd(opts *options) *cobra.Command {
	var listen string
	var token string
	var tlsCert string
	var tlsKey string
	cmd := &cobra.Command{
		Use:   "server",
		Short: "Run the Recall sync server",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := storeFrom(*opts).Migrate(cmd.Context()); err != nil {
				return err
			}
			server := &http.Server{
				Addr:              listen,
				Handler:           recall.NewSyncServer(storeFrom(*opts), token).Handler(),
				ReadHeaderTimeout: 5 * time.Second,
			}
			errCh := make(chan error, 1)
			go func() {
				if tlsCert != "" || tlsKey != "" {
					if tlsCert == "" || tlsKey == "" {
						errCh <- fmt.Errorf("--tls-cert and --tls-key must be provided together")
						return
					}
					fmt.Fprintln(cmd.OutOrStdout(), "listening:", "https://"+listen)
					errCh <- server.ListenAndServeTLS(tlsCert, tlsKey)
					return
				}
				fmt.Fprintln(cmd.OutOrStdout(), "listening:", "http://"+listen)
				errCh <- server.ListenAndServe()
			}()
			select {
			case <-cmd.Context().Done():
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := server.Shutdown(shutdownCtx); err != nil {
					return err
				}
				return nil
			case err := <-errCh:
				if errors.Is(err, http.ErrServerClosed) {
					return nil
				}
				return err
			}
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1:8765", "server listen address")
	cmd.Flags().StringVar(&token, "token", envFirst("RECALL_SYNC_TOKEN", "RECLAUDE_SYNC_TOKEN", "CLAUDE_RECALL_SYNC_TOKEN"), "required sync auth token; defaults to RECALL_SYNC_TOKEN or legacy RECLAUDE_SYNC_TOKEN/CLAUDE_RECALL_SYNC_TOKEN")
	cmd.Flags().StringVar(&tlsCert, "tls-cert", "", "TLS certificate path for direct HTTPS serving")
	cmd.Flags().StringVar(&tlsKey, "tls-key", "", "TLS private key path for direct HTTPS serving")
	return cmd
}

func newHookCmd(opts *options) *cobra.Command {
	var source string
	cmd := &cobra.Command{
		Use:   "hook [EVENT]",
		Short: "Import from a harness hook nudge",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			eventName := "hook"
			if len(args) > 0 {
				eventName = args[0]
			}
			payload, err := readJSON(cmd.InOrStdin())
			if err != nil {
				return err
			}
			hookSource := source
			if strings.EqualFold(strings.TrimSpace(hookSource), "auto") {
				if payloadSource, ok := findStringKey(payload, "source"); ok {
					hookSource = payloadSource
				}
			}
			var paths []string
			if transcriptPath, ok := findStringKey(payload, "transcript_path"); ok {
				paths = []string{transcriptPath}
			}
			targets, err := importTargets(*opts, hookSource)
			if err != nil {
				return err
			}
			results, err := runImports(cmd.Context(), storeFrom(*opts), targets, paths, recall.DefaultImportOptions())
			if err != nil {
				return err
			}
			writeImportResults(cmd.OutOrStdout(), results, "hook="+eventName+" ")
			if errors := importErrorCount(results); errors > 0 {
				return fmt.Errorf("import completed with %d errors", errors)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&source, "source", "auto", "transcript source: auto, claude, codex, or both")
	return cmd
}

func storeFrom(opts options) *recall.Store {
	return recall.NewStore(opts.dbPath)
}

func rootFrom(opts options) string {
	return recall.TranscriptRoot(opts.claudeDir)
}

type importTarget struct {
	Source      string
	Root        string
	Adapter     recall.HarnessAdapter
	EnrichCodex bool
	CodexDir    string
}

type importRunResult struct {
	Target     importTarget
	Stats      recall.ImportStats
	CodexState recall.CodexStateStats
}

func importTargets(opts options, source string) ([]importTarget, error) {
	switch normalizeImportSource(source) {
	case "claude":
		return []importTarget{claudeImportTarget(opts)}, nil
	case "codex":
		return []importTarget{codexImportTarget(opts)}, nil
	case "both", "auto":
		return []importTarget{claudeImportTarget(opts), codexImportTarget(opts)}, nil
	default:
		return nil, fmt.Errorf("unsupported import source %q; use auto, claude, codex, or both", source)
	}
}

func claudeImportTarget(opts options) importTarget {
	return importTarget{
		Source:  "claude",
		Root:    recall.TranscriptRoot(opts.claudeDir),
		Adapter: recall.ClaudeAdapter{},
	}
}

func codexImportTarget(opts options) importTarget {
	return importTarget{
		Source:      "codex",
		Root:        recall.CodexSessionRoot(opts.codexDir),
		Adapter:     recall.CodexAdapter{},
		EnrichCodex: true,
		CodexDir:    opts.codexDir,
	}
}

func normalizeImportSource(source string) string {
	source = strings.ToLower(strings.TrimSpace(source))
	source = strings.ReplaceAll(source, "_", "-")
	switch source {
	case "", "auto":
		return "auto"
	case "all", "both":
		return "both"
	case "claude", "claude-code", "claudecode":
		return "claude"
	case "codex", "codex-tui", "codex-cli":
		return "codex"
	default:
		return source
	}
}

func runImports(ctx context.Context, store *recall.Store, targets []importTarget, paths []string, opts recall.ImportOptions) ([]importRunResult, error) {
	if len(targets) == 0 {
		return nil, errors.New("no import targets configured")
	}
	groups, err := groupImportPaths(targets, paths)
	if err != nil {
		return nil, err
	}
	results := make([]importRunResult, 0, len(targets))
	for _, target := range targets {
		targetPaths := groups[target.Source]
		if len(paths) > 0 && len(targetPaths) == 0 {
			continue
		}
		importer := recall.NewImporter(store, target.Root)
		importer.Adapter = target.Adapter
		result := importRunResult{Target: target}
		if len(paths) > 0 {
			result.Stats, err = importer.ImportPathsWithOptions(ctx, targetPaths, opts)
		} else {
			result.Stats, err = importer.ImportAllWithOptions(ctx, opts)
		}
		if err != nil {
			return append(results, result), err
		}
		if target.EnrichCodex {
			result.CodexState, err = store.EnrichCodexState(ctx, target.CodexDir)
			if err != nil {
				return append(results, result), err
			}
		}
		results = append(results, result)
	}
	return results, nil
}

func groupImportPaths(targets []importTarget, paths []string) (map[string][]string, error) {
	groups := map[string][]string{}
	if len(paths) == 0 {
		return groups, nil
	}
	if len(targets) == 1 {
		for _, path := range paths {
			groups[targets[0].Source] = append(groups[targets[0].Source], path)
		}
		return groups, nil
	}
	for _, path := range paths {
		target, ok := inferImportTarget(targets, path)
		if !ok {
			return nil, fmt.Errorf("could not infer transcript source for %q; pass --source claude or --source codex", path)
		}
		groups[target.Source] = append(groups[target.Source], path)
	}
	return groups, nil
}

func inferImportTarget(targets []importTarget, path string) (importTarget, bool) {
	for _, target := range targets {
		if pathWithinRoot(path, target.Root) {
			return target, true
		}
	}
	return importTarget{}, false
}

func pathWithinRoot(path, root string) bool {
	path = filepath.Clean(recall.ExpandHome(path))
	root = filepath.Clean(recall.ExpandHome(root))
	absPath, err := filepath.Abs(path)
	if err == nil {
		path = absPath
	}
	absRoot, err := filepath.Abs(root)
	if err == nil {
		root = absRoot
	}
	if path == root {
		return true
	}
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator))
}

func writeImportResults(out io.Writer, results []importRunResult, prefix string) {
	for _, result := range results {
		fmt.Fprintf(out, "%ssource=%s root=%s %s\n", prefix, result.Target.Source, result.Target.Root, result.Stats.String())
		if result.Target.EnrichCodex && result.CodexState.StatePath != "" {
			fmt.Fprintf(out, "%ssource=%s %s\n", prefix, result.Target.Source, result.CodexState.String())
		}
	}
}

func importErrorCount(results []importRunResult) int {
	errors := 0
	for _, result := range results {
		errors += result.Stats.Errors
	}
	return errors
}

func writeDoctor(ctx context.Context, out io.Writer, store *recall.Store, opts options) error {
	stats, err := recall.NewSearchEngine(store).Stats(ctx)
	if err != nil {
		return err
	}
	claudeRoot := recall.TranscriptRoot(opts.claudeDir)
	codexRoot := recall.CodexSessionRoot(opts.codexDir)
	fmt.Fprintln(out, "db:", store.Path)
	fmt.Fprintln(out, "claude_config_dir:", filepath.Dir(claudeRoot))
	fmt.Fprintln(out, "claude_transcript_root:", claudeRoot)
	fmt.Fprintln(out, "claude_transcript_root_exists:", pathExists(claudeRoot))
	if pathExists(claudeRoot) {
		count, err := countTranscripts(claudeRoot)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "claude_transcripts_found:", count)
	}
	fmt.Fprintln(out, "codex_config_dir:", recall.CodexConfigDir(opts.codexDir))
	fmt.Fprintln(out, "codex_transcript_root:", codexRoot)
	fmt.Fprintln(out, "codex_transcript_root_exists:", pathExists(codexRoot))
	if pathExists(codexRoot) {
		count, err := countTranscripts(codexRoot)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "codex_transcripts_found:", count)
	}
	codexStatePath := recall.CodexStatePath(opts.codexDir)
	fmt.Fprintln(out, "codex_state_path:", codexStatePath)
	fmt.Fprintln(out, "codex_state_exists:", pathExists(codexStatePath))
	if err := checkFTS5(ctx); err != nil {
		fmt.Fprintln(out, "sqlite_fts5:", "missing")
	} else {
		fmt.Fprintln(out, "sqlite_fts5:", "ok")
	}
	fmt.Fprintln(out, "sqlite_vec: not configured")
	fmt.Fprintln(out, "chunks:", stats.Chunks)
	fmt.Fprintln(out, "commands:", stats.Commands)
	fmt.Fprintln(out, "command_runs:", stats.Runs)
	fmt.Fprintln(out, "errors:", stats.Errors)
	fmt.Fprintln(out, "events:", stats.Events)
	fmt.Fprintln(out, "files:", stats.Files)
	fmt.Fprintln(out, "sessions:", stats.Sessions)
	fmt.Fprintln(out, "sources:", stats.Sources)
	return nil
}

func writeEvidencePack(out io.Writer, pack recall.EvidencePack, format string) error {
	switch strings.ToLower(format) {
	case "json":
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(pack)
	case "md", "markdown", "agent-md":
		_, err := fmt.Fprintln(out, pack.Markdown())
		return err
	default:
		return fmt.Errorf("unsupported format %q", format)
	}
}

func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func writeRescueSessions(out io.Writer, sessions []recall.RescueSessionSummary) {
	if len(sessions) == 0 {
		fmt.Fprintln(out, "No sessions.")
		return
	}
	for index, session := range sessions {
		title := firstNonEmpty(session.Title, "(untitled)")
		fmt.Fprintf(out, "%d. risk=%s tokens=%d bytes=%d session=%s\n", index+1, session.Risk, session.EstimatedTokens, session.TranscriptBytes, session.SessionID)
		fmt.Fprintf(out, "   title=%s\n", oneLine(title, 140))
		fmt.Fprintf(out, "   project=%s updated=%s events=%d messages=%d\n", firstNonEmpty(session.ProjectPath, "-"), firstNonEmpty(session.UpdatedAt, "-"), session.EventCount, session.MessageCount)
		fmt.Fprintf(out, "   path=%s\n", session.SourcePath)
	}
}

func writeRescuePlan(out io.Writer, plan recall.RescuePlan) {
	fmt.Fprintf(out, "session=%s risk=%s tokens=%d bytes=%d\n", plan.Session.SessionID, plan.Session.Risk, plan.EstimatedTokens, plan.TranscriptBytes)
	fmt.Fprintf(out, "title=%s\n", firstNonEmpty(plan.Session.Title, "(untitled)"))
	fmt.Fprintf(out, "exclude_candidates=%d estimated_savings=%d\n\n", plan.Suggestions.ExcludeCandidates, plan.Suggestions.EstimatedSavings)
	for _, event := range plan.Events {
		marker := " "
		if event.SuggestedAction == "exclude" {
			marker = "!"
		}
		fmt.Fprintf(out, "%s seq=%d tokens=%d bytes=%d kind=%s tool=%s\n", marker, event.Seq, event.EstimatedTokens, event.Bytes, firstNonEmpty(event.Kind, "-"), firstNonEmpty(event.ToolName, "-"))
		if event.SuggestionReason != "" {
			fmt.Fprintf(out, "  suggestion=%s reason=%s\n", event.SuggestedAction, event.SuggestionReason)
		}
		if len(event.Files) > 0 {
			var files []string
			for _, file := range event.Files {
				files = append(files, file.Path)
			}
			fmt.Fprintf(out, "  files=%s\n", strings.Join(files, ", "))
		}
		if len(event.Commands) > 0 {
			fmt.Fprintf(out, "  commands=%s\n", oneLine(strings.Join(event.Commands, " | "), 180))
		}
		if event.Preview != "" {
			fmt.Fprintf(out, "  %s\n", oneLine(event.Preview, 220))
		}
	}
}

func writeTeleportPack(out io.Writer, pack recall.TeleportPack, format string) error {
	switch strings.ToLower(format) {
	case "json":
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(pack)
	case "md", "markdown", "agent-md":
		_, err := fmt.Fprintln(out, pack.Markdown())
		return err
	default:
		return fmt.Errorf("unsupported format %q", format)
	}
}

func writeTeleportResume(out io.Writer, pack recall.TeleportPack, report recall.TeleportResumeReport, format string) error {
	switch strings.ToLower(format) {
	case "json":
		payload := struct {
			Report recall.TeleportResumeReport `json:"report"`
			Pack   recall.TeleportPack         `json:"pack"`
		}{Report: report, Pack: pack}
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(payload)
	case "md", "markdown":
		_, err := fmt.Fprintln(out, report.Markdown())
		return err
	case "agent-md":
		_, err := fmt.Fprintln(out, report.AgentMarkdown(pack))
		return err
	default:
		return fmt.Errorf("unsupported format %q", format)
	}
}

func writeSearchResults(out io.Writer, results []recall.SearchResult) {
	if len(results) == 0 {
		fmt.Fprintln(out, "No results.")
		return
	}
	for index, result := range results {
		title := nullString(result.SessionName, "(untitled)")
		fmt.Fprintf(out, "%d. chunk=%s session=%s\n", index+1, result.ChunkID, result.SessionID)
		fmt.Fprintf(out, "   source=%s project=%s updated=%s\n", nullString(result.SourceKind, "-"), nullString(result.ProjectPath, "-"), nullString(result.UpdatedAt, "-"))
		fmt.Fprintf(out, "   event=%s ts=%s role=%s kind=%s tool=%s\n", result.EventID, nullString(result.Timestamp, "-"), nullString(result.Role, "-"), nullString(result.Kind, "-"), nullString(result.ToolName, "-"))
		fmt.Fprintf(out, "   title=%s\n", oneLine(title, 120))
		why := "recent"
		if len(result.Why) > 0 {
			why = strings.Join(result.Why, ", ")
		}
		fmt.Fprintf(out, "   why=%s\n", why)
		fmt.Fprintf(out, "   %s\n", oneLine(result.Snippet, 300))
	}
}

func writeSearchResultsJSON(out io.Writer, results []recall.SearchResult) error {
	type searchFile struct {
		Path      string `json:"path"`
		Operation string `json:"operation,omitempty"`
	}
	type searchItem struct {
		ChunkID         string       `json:"chunk_id"`
		SessionID       string       `json:"session_id"`
		EventID         string       `json:"event_id"`
		EventSeq        int          `json:"event_seq"`
		Handle          string       `json:"handle"`
		Title           string       `json:"title,omitempty"`
		ProjectPath     string       `json:"project_path,omitempty"`
		SourceKind      string       `json:"source_kind,omitempty"`
		UpdatedAt       string       `json:"updated_at,omitempty"`
		Timestamp       string       `json:"timestamp,omitempty"`
		Role            string       `json:"role,omitempty"`
		Kind            string       `json:"kind,omitempty"`
		ToolName        string       `json:"tool_name,omitempty"`
		Snippet         string       `json:"snippet"`
		Score           float64      `json:"score"`
		Why             []string     `json:"why,omitempty"`
		Files           []searchFile `json:"files,omitempty"`
		Commands        []string     `json:"commands,omitempty"`
		TeleportCommand string       `json:"teleport_command"`
	}
	items := make([]searchItem, 0, len(results))
	for _, result := range results {
		item := searchItem{
			ChunkID:         result.ChunkID,
			SessionID:       result.SessionID,
			EventID:         result.EventID,
			EventSeq:        result.EventSeq,
			Handle:          searchHandle(result),
			Title:           nullString(result.SessionName, ""),
			ProjectPath:     nullString(result.ProjectPath, ""),
			SourceKind:      nullString(result.SourceKind, ""),
			UpdatedAt:       nullString(result.UpdatedAt, ""),
			Timestamp:       nullString(result.Timestamp, ""),
			Role:            nullString(result.Role, ""),
			Kind:            nullString(result.Kind, ""),
			ToolName:        nullString(result.ToolName, ""),
			Snippet:         oneLine(result.Snippet, 500),
			Score:           result.Score,
			Why:             result.Why,
			Commands:        result.Commands,
			TeleportCommand: "recall teleport here " + result.SessionID,
		}
		for _, file := range result.Files {
			item.Files = append(item.Files, searchFile{Path: file.Path, Operation: file.Operation})
		}
		items = append(items, item)
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(items)
}

func searchHandle(result recall.SearchResult) string {
	handle := fmt.Sprintf("recall://session/%s/event/%d", result.SessionID, result.EventSeq)
	if result.ChunkID != "" {
		handle += "/chunk/" + result.ChunkID
	}
	if result.EventID != "" {
		handle += "?event=" + result.EventID
	}
	return handle
}

func writeCommandResults(out io.Writer, results []recall.CommandResult) {
	if len(results) == 0 {
		fmt.Fprintln(out, "No commands.")
		return
	}
	for index, result := range results {
		fmt.Fprintf(out, "%d. cmd=%s\n", index+1, oneLine(result.Command, 180))
		fmt.Fprintf(out, "   session=%s turn=%d source=%s project=%s\n", result.SessionID, result.EventSeq, nullString(result.SourceKind, "-"), nullString(result.ProjectPath, "-"))
		fmt.Fprintf(out, "   ts=%s tool=%s title=%s\n", nullString(result.Timestamp, "-"), nullString(result.ToolName, "-"), oneLine(nullString(result.SessionName, "(untitled)"), 120))
		for _, file := range result.Files {
			if file.Operation != "" {
				fmt.Fprintf(out, "   file=%s (%s)\n", file.Path, file.Operation)
			} else {
				fmt.Fprintf(out, "   file=%s\n", file.Path)
			}
		}
	}
}

func writeFailureResults(out io.Writer, results []recall.CommandRunResult) {
	if len(results) == 0 {
		fmt.Fprintln(out, "No failures.")
		return
	}
	for index, result := range results {
		fmt.Fprintf(out, "%d. status=%s cmd=%s\n", index+1, result.Status, oneLine(result.Command, 180))
		fmt.Fprintf(out, "   session=%s turn=%d source=%s project=%s\n", result.SessionID, result.EventSeq, nullString(result.SourceKind, "-"), nullString(result.ProjectPath, "-"))
		fmt.Fprintf(out, "   ts=%s title=%s\n", nullString(result.Timestamp, "-"), oneLine(nullString(result.SessionName, "(untitled)"), 120))
		if result.ExitCode.Valid {
			fmt.Fprintf(out, "   exit_code=%d\n", result.ExitCode.Int64)
		}
		if result.ResultExcerpt.Valid && result.ResultExcerpt.String != "" {
			fmt.Fprintf(out, "   result=%s\n", oneLine(result.ResultExcerpt.String, 220))
		}
	}
}

func writeFileResults(out io.Writer, results []recall.FileResult) {
	if len(results) == 0 {
		fmt.Fprintln(out, "No files.")
		return
	}
	for index, result := range results {
		fmt.Fprintf(out, "%d. file=%s operation=%s\n", index+1, result.Path, nullString(result.Operation, "-"))
		fmt.Fprintf(out, "   session=%s turn=%d source=%s project=%s\n", result.SessionID, result.EventSeq, nullString(result.SourceKind, "-"), nullString(result.ProjectPath, "-"))
		fmt.Fprintf(out, "   ts=%s tool=%s title=%s\n", nullString(result.Timestamp, "-"), nullString(result.ToolName, "-"), oneLine(nullString(result.SessionName, "(untitled)"), 120))
		for _, command := range result.Commands {
			fmt.Fprintln(out, "   cmd="+oneLine(command, 180))
		}
	}
}

func writeSessionSummaries(out io.Writer, sessions []recall.SessionSummary) {
	if len(sessions) == 0 {
		fmt.Fprintln(out, "No sessions.")
		return
	}
	for index, session := range sessions {
		title := firstNonEmpty(nullString(session.Name, ""), "(untitled)")
		fmt.Fprintf(out, "%d. session=%s title=%s\n", index+1, session.ID, oneLine(title, 140))
		fmt.Fprintf(out, "   source=%s project=%s updated=%s branch=%s\n", nullString(session.SourceKind, "-"), nullString(session.ProjectPath, "-"), nullString(session.UpdatedAt, "-"), nullString(session.GitBranch, "-"))
		if meta := sessionHarnessMeta(session.Session); meta != "" {
			fmt.Fprintf(out, "   %s\n", meta)
		}
		fmt.Fprintf(out, "   messages=%d files=%d commands=%d\n", session.MessageCount, session.FileCount, session.CommandCount)
		fmt.Fprintf(out, "   path=%s\n", session.SourcePath)
	}
}

func writeSession(out io.Writer, session recall.Session, events []recall.Event) {
	fmt.Fprintln(out, "session="+session.ID)
	fmt.Fprintln(out, "source="+nullString(session.SourceKind, "-"))
	fmt.Fprintln(out, "project="+nullString(session.ProjectPath, "-"))
	fmt.Fprintln(out, "path="+session.SourcePath)
	fmt.Fprintf(out, "started=%s updated=%s\n", nullString(session.StartedAt, "-"), nullString(session.UpdatedAt, "-"))
	if meta := sessionHarnessMeta(session); meta != "" {
		fmt.Fprintln(out, meta)
	}
	if session.Name.Valid {
		fmt.Fprintln(out, "title="+oneLine(session.Name.String, 160))
	}
	if session.Preview.Valid && session.Preview.String != "" {
		fmt.Fprintln(out, "preview="+oneLine(session.Preview.String, 220))
	}
	fmt.Fprintln(out)
	for _, event := range events {
		fmt.Fprintf(out, "[%d] %s %s %s %s %s\n", event.Seq, nullString(event.Timestamp, "-"), nullString(event.Role, "-"), nullString(event.Kind, "-"), nullString(event.ToolName, ""), event.ID)
		for _, file := range event.Files {
			if file.Operation != "" {
				fmt.Fprintf(out, "  file: %s (%s)\n", file.Path, file.Operation)
			} else {
				fmt.Fprintf(out, "  file: %s\n", file.Path)
			}
		}
		for _, command := range event.Commands {
			fmt.Fprintln(out, "  cmd:", oneLine(command, 180))
		}
		if event.Text != "" {
			fmt.Fprintln(out, indent(event.Text, "  "))
		}
		fmt.Fprintln(out)
	}
}

func sessionHarnessMeta(session recall.Session) string {
	var parts []string
	if value := nullString(session.ThreadSource, ""); value != "" {
		parts = append(parts, "thread="+value)
	}
	if value := nullString(session.ModelProvider, ""); value != "" {
		model := value
		if modelName := nullString(session.Model, ""); modelName != "" {
			model += "/" + modelName
		}
		parts = append(parts, "model="+model)
	}
	if value := nullString(session.AgentNickname, ""); value != "" {
		agent := value
		if role := nullString(session.AgentRole, ""); role != "" {
			agent += ":" + role
		}
		parts = append(parts, "agent="+agent)
	} else if value := nullString(session.AgentRole, ""); value != "" {
		parts = append(parts, "agent="+value)
	}
	if session.Archived {
		parts = append(parts, "archived=true")
	}
	return strings.Join(parts, " ")
}

func checkFTS5(ctx context.Context) error {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, "CREATE VIRTUAL TABLE IF NOT EXISTS _fts5_check USING fts5(content)")
	return err
}

func countTranscripts(root string) (int, error) {
	count := 0
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() && strings.EqualFold(filepath.Ext(path), ".jsonl") {
			count++
		}
		return nil
	})
	return count, err
}

func readJSON(in io.Reader) (any, error) {
	raw, err := io.ReadAll(in)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func readTeleportPack(stdin io.Reader, path string) (recall.TeleportPack, error) {
	var input io.Reader
	if path == "-" {
		input = stdin
	} else {
		file, err := os.Open(path)
		if err != nil {
			return recall.TeleportPack{}, err
		}
		defer file.Close()
		input = file
	}
	var pack recall.TeleportPack
	decoder := json.NewDecoder(input)
	if err := decoder.Decode(&pack); err != nil {
		return recall.TeleportPack{}, err
	}
	return pack, nil
}

func findStringKey(value any, key string) (string, bool) {
	switch typed := value.(type) {
	case map[string]any:
		if value, ok := typed[key].(string); ok && value != "" {
			return value, true
		}
		for _, nested := range typed {
			if value, ok := findStringKey(nested, key); ok {
				return value, true
			}
		}
	case []any:
		for _, nested := range typed {
			if value, ok := findStringKey(nested, key); ok {
				return value, true
			}
		}
	}
	return "", false
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func envFirst(names ...string) string {
	for _, name := range names {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return ""
}

func resolveSyncKey(encoded, keyPath string) ([]byte, string, error) {
	if strings.TrimSpace(encoded) != "" {
		key, err := recall.DecodeSyncKey(encoded)
		if err != nil {
			return nil, "", err
		}
		return key, recall.EncodeSyncKey(key), nil
	}
	return recall.LoadOrCreateSyncKey(keyPath)
}

func nullString(value sql.NullString, fallback string) string {
	if value.Valid && value.String != "" {
		return value.String
	}
	return fallback
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func oneLine(value string, limit int) string {
	text := strings.Join(strings.Fields(value), " ")
	if len(text) <= limit {
		return text
	}
	return strings.TrimSpace(text[:limit-1]) + "..."
}

func indent(text, prefix string) string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		lines[index] = prefix + line
	}
	return strings.Join(lines, "\n")
}
