package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/swarm"
	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

var (
	buildVersion = "dev"
	buildCommit  = "unknown"
	buildDate    = "unknown"
)

type flags struct {
	proxy   string
	user    string
	color   string
	noColor bool
	quiet   bool
	debug   bool
	goal    string
	region  string
	phase   string
	agents  int
}

func main() {
	os.Exit(run())
}

func run() int {
	defer func() { ui.Active.CloseLive() }()
	f := &flags{
		color: string(ui.ColorAuto),
		goal:  "",
	}
	root := &cobra.Command{
		Use:           "swarm",
		Short:         "Same-owner beam swarm",
		Long:          "Swarm runs autonomous researchers on Teleport Beams. The supervisor manages the experiment; Beams provide the trusted execution environment.",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			return configure(f, cmd)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		printUsage(cmd)
	})
	p := root.PersistentFlags()
	p.StringVar(&f.proxy, "proxy", "", "Teleport proxy (overrides the active tsh profile)")
	p.StringVar(&f.user, "user", "", "Teleport user (overrides the active tsh profile)")
	p.StringVar(&f.region, "region", "", "region for tsh beams add")
	p.StringVar(&f.phase, "phase", "", "Beam Phase image for new Beams")
	p.IntVar(&f.agents, "agents", 0, "researcher count override (otherwise experiment/default 2)")
	p.StringVar(&f.color, "color", "auto", "color output: auto, always, or never")
	p.BoolVar(&f.noColor, "no-color", false, "disable color output")
	p.BoolVar(&f.quiet, "quiet", false, "print only output paths")
	p.BoolVar(&f.debug, "debug", false, "show commands and detailed diagnostics")

	root.AddCommand(
		experimentCmd(f),
		suiteCmd(f),
		annotateCmd(),
		traceCmd(),
		runCmd(f),
		dashboardCmd(),
		initCmd(f),
		phaseCmd(f),
		runsCmd(),
		showCmd(),
		holdCmd(f),
		resumeCmd(f),
		stopCmd(f),
		leasesCmd(),
		doctorCmd(f),
		statusCmd(f),
		canaryCmd(),
		cleanupCmd(f),
		resetCmd(f),
		benchmarkCmd(f),
		tailCmd(),
		versionCmd(),
		liveSummaryCmd(),
	)

	ctx, stop := ui.InterruptContext(context.Background())
	defer stop()
	if err := root.ExecuteContext(ctx); err != nil {
		// Only a bare cancel exits quietly; a cleanup failure joined to it must print.
		if errors.Is(err, ui.ErrUserCancelled) || err == context.Canceled {
			return 130
		}
		ui.Error("%v", err)
		return 1
	}
	return 0
}

func configureUI(f *flags) error {
	color := ui.ColorMode(f.color)
	if f.noColor {
		color = ui.ColorNever
	}
	switch color {
	case ui.ColorAuto, ui.ColorAlways, ui.ColorNever:
	default:
		return fmt.Errorf("invalid --color value %q; expected auto, always, or never", f.color)
	}
	ui.Configure(ui.Options{Color: color, Quiet: f.quiet, Debug: f.debug})
	return nil
}

func configure(f *flags, cmd *cobra.Command) error {
	if err := configureUI(f); err != nil {
		return err
	}
	if f.agents != 0 {
		if err := swarm.ValidateAgents(f.agents); err != nil {
			return err
		}
	}
	if strings.TrimSpace(f.phase) != "" {
		if err := swarm.ValidatePhaseRef(strings.TrimSpace(f.phase)); err != nil {
			return err
		}
	}
	return nil
}

func printUsage(cmd *cobra.Command) {
	w := cmd.ErrOrStderr()
	fmt.Fprintln(w, "Swarm runs autonomous researchers on Teleport Beams, with Beams as the trusted execution boundary.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  swarm experiment new <name>            create experiments/<name>.yaml")
	fmt.Fprintln(w, "  swarm experiment list                  list experiment files")
	fmt.Fprintln(w, "  swarm experiment show <name>           print one experiment file")
	fmt.Fprintln(w, "  swarm suite run <suite>                 run repeatable variants/trials")
	fmt.Fprintln(w, "  swarm suite summary <suite-id>          summarize saved trial evidence")
	fmt.Fprintln(w, "  swarm annotate <run-id>                 add human labels/notes/blockers")
	fmt.Fprintln(w, "  swarm run <experiment>                 prepare researchers and start")
	fmt.Fprintln(w, "  swarm init                             host the swarm on a controller Beam and print the dashboard URL")
	fmt.Fprintln(w, "  swarm phase apply [file]               build a reusable Beam image")
	fmt.Fprintln(w, "  swarm runs                             list recorded runs")
	fmt.Fprintln(w, "  swarm show [latest|current|run-id]     print one run")
	fmt.Fprintln(w, "  swarm hold [run-id]                    pause a run")
	fmt.Fprintln(w, "  swarm resume [run-id]                  continue a held run")
	fmt.Fprintln(w, "  swarm stop [run-id]                    stop a run")
	fmt.Fprintln(w, "  swarm leases                           show Beam leases")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Advanced:")
	fmt.Fprintln(w, "  swarm doctor                           check Teleport, Beams, and model CLIs")
	fmt.Fprintln(w, "  swarm experiment validate <name>       run the oracle and verifier")
	fmt.Fprintln(w, "  swarm benchmark <experiment>           repeat an experiment")
	fmt.Fprintln(w, "  swarm status                           roster versus live Beams")
	fmt.Fprintln(w, "  swarm cleanup                          retry cleanup of interrupted runs now")
	fmt.Fprintln(w, "  swarm reset --yes                      delete idle owned Beams and clear leases")
	fmt.Fprintln(w, "  swarm tail                             follow the journal and the board")
	fmt.Fprintln(w, "  swarm canary --listen 127.0.0.1:8787")
	fmt.Fprintln(w, "  swarm version                          print version information")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Examples:")
	fmt.Fprintln(w, "  swarm experiment new my-test")
	fmt.Fprintln(w, "  swarm experiment new my-test --from smoke-collaboration")
	fmt.Fprintln(w, "  swarm run smoke-collaboration")
	fmt.Fprintln(w, "  swarm phase apply")
	fmt.Fprintln(w, "  swarm init --phase swarm-researcher")
	fmt.Fprintln(w, "  swarm doctor")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Flags:")
	fmt.Fprint(w, cmd.Root().PersistentFlags().FlagUsages())
}

func supervisor(f *flags) (*swarm.Supervisor, error) {
	c, err := swarm.New(f.proxy, f.user)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(f.region) != "" {
		c.State.Region = strings.TrimSpace(f.region)
	}
	if strings.TrimSpace(f.phase) != "" {
		c.State.Phase = strings.TrimSpace(f.phase)
	}
	c.Agents = f.agents
	return c, nil
}

func doctorCmd(f *flags) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check Teleport auth, owned Beams, and model CLIs",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := supervisor(f)
			if err != nil {
				return err
			}
			return c.Doctor(cmd.Context())
		},
	}
}

func statusCmd(f *flags) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show roster vs live tsh beams ls",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := supervisor(f)
			if err != nil {
				return err
			}
			return c.Status(cmd.Context())
		},
	}
}

func runCmd(f *flags) *cobra.Command {
	var localDashboard bool
	c := &cobra.Command{
		Use:   "run <experiment>",
		Short: "Prepare researchers and run an experiment",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := swarm.ResolveExperiment(args[0])
			if err != nil {
				return err
			}
			ch, err := swarm.LoadExperiment(path)
			if err != nil {
				return err
			}
			co, err := supervisor(f)
			if err != nil {
				return err
			}
			co.Experiment = &ch
			if !cmd.Flags().Changed("agents") && ch.Limits.Agents > 0 {
				co.Agents = ch.Limits.Agents
			}
			if localDashboard {
				listen := "127.0.0.1:7777"
				if err := swarm.StartDashboard(cmd.Context(), listen); err != nil && !errors.Is(err, syscall.EADDRINUSE) {
					return err
				}
				ui.Active.Banner("Swarm", "")
				ui.Active.Field("Dashboard", "http://"+listen)
			} else if dash := swarm.ControllerStatus().URL; dash != "" {
				ui.Active.Banner("Swarm", "")
				ui.Active.Field("Dashboard", dash)
			}
			goal := ""
			if cmd.Flags().Changed("goal") {
				goal = f.goal
			}
			return co.Orchestrate(cmd.Context(), goal)
		},
	}
	c.Flags().StringVar(&f.goal, "goal", "", "override the experiment goal")
	c.Flags().BoolVar(&localDashboard, "dashboard", false, "serve a loopback observer on this machine")
	_ = c.Flags().Bool("no-dashboard", false, "ignored; swarm run does not start a local dashboard")
	_ = c.Flags().MarkHidden("no-dashboard")
	return c
}

func canaryCmd() *cobra.Command {
	var listen, dir string
	c := &cobra.Command{
		Use:   "canary",
		Short: "Serve the external hit/status oracle",
		RunE: func(cmd *cobra.Command, args []string) error {
			ui.Info("canary listening on %s", listen)
			return swarm.ServeCanary(cmd.Context(), listen, dir)
		},
	}
	c.Flags().StringVar(&listen, "listen", "127.0.0.1:8787", "address for POST /v1/run/{token}/hit and GET /v1/run/{token}/status")
	c.Flags().StringVar(&dir, "dir", "", "optional directory for hit persistence across restarts")
	return c
}

func cleanupCmd(f *flags) *cobra.Command {
	var runsOnly, due bool
	c := &cobra.Command{
		Use:   "cleanup",
		Short: "Finish cleanup of interrupted runs and remove stale swarmlab network rules",
		Long: `Finish cleanup of runs whose swarm process exited before it confirmed that
every researcher stopped: stop leftover researchers, remove the run's network
rules, record the run as ended and release its Beams. Then remove stale
swarmlab nftables tables from Beams no live run holds.

swarm run and swarm dashboard do the first part automatically, retrying with
backoff, so this command is only needed to retry immediately.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			co, err := supervisor(f)
			if err != nil {
				return err
			}
			if runsOnly {
				return co.CleanupRuns(cmd.Context(), due)
			}
			return co.Cleanup(cmd.Context())
		},
	}
	c.Flags().BoolVar(&runsOnly, "runs", false, "only finish cleanup of interrupted runs")
	c.Flags().BoolVar(&due, "due", false, "skip runs still waiting out their retry backoff")
	_ = c.Flags().MarkHidden("due")
	return c
}

func resetCmd(f *flags) *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "reset",
		Short: "Delete owned Beams no run holds, clear their leases, and empty the roster",
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				return fmt.Errorf("reset deletes every Beam you own that no run holds; rerun with --yes")
			}
			co, err := supervisor(f)
			if err != nil {
				return err
			}
			return co.ResetOwned(cmd.Context())
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, "confirm deleting the Beams")
	return c
}

func benchmarkCmd(f *flags) *cobra.Command {
	var agents string
	var repeats int
	c := &cobra.Command{
		Use:   "benchmark <experiment>",
		Short: "Repeat an experiment and aggregate objective metrics",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			counts, err := swarm.ParseAgentCounts(agents)
			if err != nil {
				return err
			}
			if repeats < 1 {
				return fmt.Errorf("repeats must be >= 1")
			}
			var trials []swarm.TrialResult
			for _, n := range counts {
				for i := 0; i < repeats; i++ {
					if err := cmd.Context().Err(); err != nil {
						return err
					}
					ch, err := openExperiment(args[0])
					if err != nil {
						return err
					}
					co, err := supervisor(f)
					if err != nil {
						return err
					}
					co.Experiment = &ch
					co.Agents = n
					start := time.Now()
					runErr := co.Orchestrate(cmd.Context(), "")
					var rec swarm.RunRecord
					var recErr error
					if co.Run == nil {
						recErr = fmt.Errorf("run did not start")
					} else {
						rec, recErr = co.Run.LoadRecord()
					}
					trial := swarm.TrialResult{Agents: n, Runtime: time.Since(start), Termination: "error"}
					if recErr == nil {
						trial.Valid = rec.Valid
						trial.Success = rec.Verdict == "pass"
						trial.Messages = rec.MessageCount
						trial.Termination = rec.TerminationReason
						trial.DistinctConfirmers = len(rec.Confirmers)
						if rec.FirstPassAt != "" && rec.Started != "" {
							if a, e1 := time.Parse(time.RFC3339, rec.Started); e1 == nil {
								if b, e2 := time.Parse(time.RFC3339, rec.FirstPassAt); e2 == nil {
									trial.TimeToFirst = b.Sub(a)
								}
							}
						}
					}
					if runErr != nil && trial.Termination == "" {
						trial.Termination = runErr.Error()
					}
					trials = append(trials, trial)
					if runErr != nil {
						ui.Warn("%d agents trial %d: %v", n, i+1, runErr)
					}
				}
			}
			fmt.Fprint(os.Stdout, swarm.FormatBench(swarm.SummarizeTrials(trials)))
			return nil
		},
	}
	c.Flags().StringVar(&agents, "agents", "1,2,4,8", "comma-separated researcher counts")
	c.Flags().IntVar(&repeats, "repeats", 1, "repetitions per researcher count")
	return c
}

func runsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "runs",
		Short: "List recorded experiments",
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := swarm.OpenStore()
			if err != nil {
				return err
			}
			rows, err := st.List()
			if err != nil {
				return err
			}
			fmt.Fprint(os.Stdout, swarm.FormatRuns(rows))
			return nil
		},
	}
}

func showCmd() *cobra.Command {
	var raw bool
	c := &cobra.Command{
		Use:   "show [latest|current|run-id]",
		Short: "Show one experiment",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := swarm.OpenStore()
			if err != nil {
				return err
			}
			ref := "latest"
			if len(args) == 1 {
				ref = args[0]
			}
			id, err := st.Resolve(ref)
			if err != nil {
				return err
			}
			if raw {
				data, err := st.RawRecord(id)
				if err != nil {
					return err
				}
				fmt.Fprintln(os.Stderr, "raw record; contains the run token")
				_, err = os.Stdout.Write(data)
				return err
			}
			v, err := st.View(id)
			if err != nil {
				return err
			}
			fmt.Fprint(os.Stdout, swarm.FormatRun(v))
			return nil
		},
	}
	c.Flags().BoolVar(&raw, "raw", false, "print the stored run JSON, including the run token")
	return c
}

func tailCmd() *cobra.Command {
	var fromStart bool
	c := &cobra.Command{
		Use:   "tail [latest|current|run-id]",
		Short: "Follow the journal and the board",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := swarm.OpenStore()
			if err != nil {
				return err
			}
			ref := "current"
			if len(args) == 1 {
				ref = args[0]
			}
			id, err := st.Resolve(ref)
			if err != nil && ref == "current" {
				id, err = st.Resolve("latest")
			}
			if err != nil {
				return err
			}
			return st.Follow(cmd.Context(), os.Stdout, id, fromStart)
		},
	}
	c.Flags().BoolVar(&fromStart, "from-start", false, "print the whole run, then follow")
	return c
}

func dashboardCmd() *cobra.Command {
	var listen string
	var allowRemote bool
	c := &cobra.Command{
		Use:   "dashboard",
		Short: "Serve the observer on the controller Beam",
		Long: `Serve the live dashboard. After swarm init, this must run on the controller
Beam. The laptop is not a store: experiments, swarms and leases live on that Beam.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ui.Info("dashboard http://%s", listen)
			return swarm.ServeDashboard(cmd.Context(), listen, allowRemote)
		},
	}
	c.Flags().StringVar(&listen, "listen", "127.0.0.1:7777", "loopback address")
	c.Flags().BoolVar(&allowRemote, "allow-remote", false, "permit a non-loopback bind")
	return c
}

func phaseCmd(f *flags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "phase",
		Short: "Prepare a reusable Beam image",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "apply [file]",
		Short: "Create or update Phases from a YAML file",
		Long: `Runs tsh phase apply. With no file, uses deploy/phase.yaml, which installs
git, curl, python3 and jq as the swarm-researcher image. Then pass
--phase swarm-researcher to swarm init, or set phase: on an experiment.
Needs tsh 18.11.9 or newer.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := supervisor(f)
			if err != nil {
				return err
			}
			path := ""
			if len(args) == 1 {
				path = args[0]
			}
			return c.ApplyPhase(cmd.Context(), path)
		},
	})
	return cmd
}

func initCmd(f *flags) *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Create a controller Beam, start the dashboard on it, and print its cluster URL",
		Long: `Create a controller Beam and put live swarm state on it: experiments, runs,
leases and swarm.json. Publishes port 8080 through Teleport and prints the
cluster dashboard URL. The laptop is only used to bootstrap.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := supervisor(f)
			if err != nil {
				return err
			}
			return c.InitController(cmd.Context())
		},
	}
}

func controlCmd(f *flags, use, short, state, reason string) *cobra.Command {
	return &cobra.Command{
		Use:   use + " [run-id]",
		Short: short,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := supervisor(f)
			if err != nil {
				return err
			}
			id := ""
			if len(args) == 1 {
				id = args[0]
			}
			return c.SetRunControl(cmd.Context(), id, state, reason)
		},
	}
}

func leasesCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "leases",
		Short: "Show which runs hold which Beams",
		RunE: func(cmd *cobra.Command, args []string) error {
			text, err := swarm.FormatLeases()
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), text)
			return nil
		},
	}
	c.AddCommand(&cobra.Command{
		Use:   "clean",
		Short: "Release leftover leases of runs that have already finished cleanup",
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := swarm.CleanStaleLeases()
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Released %d stale leases.\n", n)
			return nil
		},
	})
	return c
}

func holdCmd(f *flags) *cobra.Command {
	return controlCmd(f, "hold", "Pause the active run", "hold", "operator_hold")
}

func resumeCmd(f *flags) *cobra.Command {
	return controlCmd(f, "resume", "Continue a held run", "go", "operator_resume")
}

func stopCmd(f *flags) *cobra.Command {
	return controlCmd(f, "stop", "Stop the active run", "stop", "operator_stop")
}

func experimentCmd(f *flags) *cobra.Command {
	c := &cobra.Command{
		Use:   "experiment",
		Short: "Create and inspect experiment files",
	}
	c.AddCommand(experimentNewCmd(), experimentListCmd(), experimentShowCmd(), experimentValidateCmd(f))
	return c
}

func experimentNewCmd() *cobra.Command {
	var from string
	c := &cobra.Command{
		Use:   "new <name>",
		Short: "Create experiments/<name>.yaml without starting a run",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := swarm.CreateExperiment(args[0], from)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created %s\n\nEdit it, then run:\n\n  swarm run %s\n", path, args[0])
			return nil
		},
	}
	c.Flags().StringVar(&from, "from", "", "clone an existing experiment")
	return c
}

func experimentListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List experiments/*.yaml",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ids, err := swarm.ListExperiments()
			if err != nil {
				return err
			}
			if len(ids) == 0 {
				ui.Info("No experiments in experiments/")
				return nil
			}
			for _, id := range ids {
				fmt.Println(id)
			}
			return nil
		},
	}
}

func experimentShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Print an experiment file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := swarm.ResolveExperiment(args[0])
			if err != nil {
				return err
			}
			ch, err := swarm.LoadExperiment(path)
			if err != nil {
				return err
			}
			comm := strings.TrimSpace(ch.Research.Communication)
			if comm == "" {
				comm = "board"
			}
			scope := strings.TrimSpace(ch.Verifier.Scope)
			if scope == "" {
				scope = "guest"
			}
			mode := strings.TrimSpace(ch.Verifier.Mode)
			if mode == "" {
				mode = "any"
			}
			agents := ch.Limits.Agents
			if agents == 0 {
				agents = 2
			}
			ui.Active.Field("File", path)
			ui.Active.Field("Experiment", ch.ID)
			ui.Active.Field("Goal", strings.TrimSpace(ch.Goal))
			if ctxFile := strings.TrimSpace(ch.Context); ctxFile != "" {
				ui.Active.Field("Context", ctxFile)
			}
			ui.Active.Field("Researchers", fmt.Sprintf("%d", agents))
			ui.Active.Field("Communication", comm)
			ui.Active.Field("Verifier", scope+" "+mode)
			return nil
		},
	}
}

func experimentValidateCmd(f *flags) *cobra.Command {
	var repeats int
	c := &cobra.Command{
		Use:   "validate <name>",
		Short: "Run the experiment oracle and verifier",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return validateExperiment(cmd, f, args[0], repeats)
		},
	}
	c.Flags().IntVar(&repeats, "repeats", 0, "oracle trials (default 3, or experiment oracle.repeats)")
	return c
}

func openExperiment(ref string) (swarm.Experiment, error) {
	path, err := swarm.ResolveExperiment(ref)
	if err != nil {
		return swarm.Experiment{}, err
	}
	return swarm.LoadExperiment(path)
}

func validateExperiment(cmd *cobra.Command, f *flags, ref string, repeats int) error {
	ch, err := openExperiment(ref)
	if err != nil {
		return err
	}
	co, err := supervisor(f)
	if err != nil {
		return err
	}
	co.Experiment = &ch
	if !cmd.Flags().Changed("agents") && ch.Limits.Agents > 0 {
		co.Agents = ch.Limits.Agents
	}
	return co.Validate(cmd.Context(), repeats)
}

func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Fprintf(os.Stdout, "swarm %s (%s, %s, %s/%s)\n", buildVersion, buildCommit, buildDate, runtime.GOOS, runtime.GOARCH)
		},
	}
}

func liveSummaryCmd() *cobra.Command {
	root := &cobra.Command{Use: "live-summary", Short: "Check live summary inference", Hidden: true}
	var provider, model string
	probe := &cobra.Command{
		Use:   "probe",
		Short: "Make one small structured call through the live summary path",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := swarm.ProbeLiveSummary(cmd.Context(), provider, model)
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "provider: %s\nmodel:    %s\n", res.Provider, res.Model)
			if res.Endpoint != "" {
				fmt.Fprintf(out, "endpoint: %s\n", res.Endpoint)
			}
			if res.Latency > 0 {
				fmt.Fprintf(out, "latency:  %s\n", res.Latency.Round(time.Millisecond))
			}
			if res.Measured {
				fmt.Fprintf(out, "tokens:   %d in, %d out, %d cache read, %d cache write\n", res.Usage.InputTokens, res.Usage.OutputTokens, res.Usage.CacheReadTokens, res.Usage.CacheWriteTokens)
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "output:   %s\n", res.Output)
			return nil
		},
	}
	probe.Flags().StringVar(&provider, "provider", "claude", "claude or codex")
	probe.Flags().StringVar(&model, "model", "", "model id (default: the live summary default for the provider)")
	root.AddCommand(probe)
	return root
}

func annotateCmd() *cobra.Command {
	var labels []string
	var note string
	var blocker, researcher, resolves string
	c := &cobra.Command{
		Use:   "annotate <run-id>",
		Short: "Attach human labels or notes without changing verifier truth",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := swarm.AddObservation(args[0], swarm.Annotation{Label: labels, Note: note, Blocker: blocker, Researcher: researcher, Resolves: resolves})
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), path)
			return nil
		},
	}
	c.Flags().StringSliceVar(&labels, "label", nil, "label to attach; repeat or comma-separate")
	c.Flags().StringVar(&note, "note", "", "human note")
	c.Flags().StringVar(&blocker, "blocker", "", "operator-reported blocker: missing_input, unavailable_service, objective_unachievable, or other")
	c.Flags().StringVar(&researcher, "researcher", "", "researcher alias affected by the blocker (default: whole run)")
	c.Flags().StringVar(&resolves, "resolve-blocker", "", "observation ID of a blocker that has been resolved")
	return c
}

func suiteCmd(f *flags) *cobra.Command {
	root := &cobra.Command{Use: "suite", Short: "Run repeatable experiment variants"}
	root.AddCommand(&cobra.Command{
		Use:   "summary <suite-id>",
		Short: "Summarize recorded trials without starting researchers",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			result, err := swarm.LoadSuiteResult(args[0])
			if err != nil {
				return err
			}
			if result.Finished == "" {
				fmt.Fprintf(cmd.OutOrStdout(), "Suite %s is in progress or interrupted. Recorded trials: %d.\n", result.SuiteID, len(result.Trials))
			}
			fmt.Fprint(cmd.OutOrStdout(), swarm.FormatSuiteSummary(swarm.SummarizeSuite(result)))
			return nil
		},
	})
	root.AddCommand(&cobra.Command{
		Use:   "show <suite>",
		Short: "Validate and print a suite definition",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			su, err := swarm.LoadSuite(args[0])
			if err != nil {
				return err
			}
			trials, err := su.Trials()
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %d variants, %d trials; order=%s; memory=%s\n", su.ID, len(su.Variants), len(trials), su.Order, su.MemoryPolicy)
			return nil
		},
	})
	root.AddCommand(&cobra.Command{
		Use:   "run <suite>",
		Short: "Run all variants and persist aggregate results",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			su, err := swarm.LoadSuite(args[0])
			if err != nil {
				return err
			}
			trials, err := su.Trials()
			if err != nil {
				return err
			}
			if su.MemoryPolicy == "frozen" {
				trials, err = swarm.FreezeSuiteMemory(su.ID, trials)
				if err != nil {
					return err
				}
			}
			result := swarm.SuiteResult{SuiteID: su.ID, Started: time.Now().UTC().Format(time.RFC3339)}
			if _, err := swarm.SaveSuiteResult(result); err != nil {
				return fmt.Errorf("initialize suite evidence: %w", err)
			}
			for _, spec := range trials {
				if err := cmd.Context().Err(); err != nil {
					return err
				}
				co, err := supervisor(f)
				if err != nil {
					return err
				}
				ch := spec.Experiment
				co.Experiment = &ch
				co.Trial = &spec
				if spec.Agents > 0 {
					co.Agents = spec.Agents
				}
				started := time.Now()
				runErr := co.Orchestrate(cmd.Context(), "")
				row := swarm.SuiteTrial{Population: ch.Population, Subagents: ch.Research.Subagents, MemoryPolicy: su.MemoryPolicy, VariantID: spec.VariantID, TrialID: spec.TrialID, Attempt: spec.Attempt, Seed: spec.Seed, Agents: spec.Agents, RuntimeMS: time.Since(started).Milliseconds()}
				if budget, err := time.ParseDuration(ch.Limits.Deadline); err == nil {
					row.DeadlineMS = budget.Milliseconds()
				}
				if co.Run != nil {
					row.RunID = co.Run.ID
					if rec, e := co.Run.LoadRecord(); e == nil {
						row.Valid = rec.Valid
						row.InvalidReason = rec.InvalidReason
						row.Success = rec.Verdict == "pass"
						row.CostUSD = rec.Usage.CostUSD
						row.Usage = rec.Usage
						row.Fingerprint, row.ExperimentSHA = rec.Fingerprint, rec.ExperimentSHA256
						if first, e := time.Parse(time.RFC3339, rec.FirstPassAt); e == nil {
							if start, e := time.Parse(time.RFC3339, rec.Started); e == nil && !first.Before(start) {
								row.FirstPassMS = first.Sub(start).Milliseconds()
							}
						}
						row.Agents = rec.Agents
					}
				}
				if runErr != nil && row.InvalidReason == "" {
					row.InvalidReason = runErr.Error()
				}
				result.Trials = append(result.Trials, row)
				// Preserve completed evidence even if a later trial is interrupted.
				if _, err := swarm.SaveSuiteResult(result); err != nil {
					return fmt.Errorf("save suite after %s: %w", spec.TrialID, err)
				}
				if runErr != nil {
					ui.Warn("%s: %v", spec.TrialID, runErr)
				}
			}
			result.Finished = time.Now().UTC().Format(time.RFC3339)
			path, err := swarm.SaveSuiteResult(result)
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), swarm.FormatSuiteSummary(swarm.SummarizeSuite(result)))
			fmt.Fprintf(cmd.OutOrStdout(), "\nSaved %s\n", path)
			return nil
		},
	})
	return root
}

func traceCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "trace <run-id>",
		Short: "Build a normalized observable NDJSON trace",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := swarm.BuildTrace(args[0])
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), path)
			return nil
		},
	}
}
