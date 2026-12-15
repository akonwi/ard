package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// Run uses the Go implementation of check when no Ard entry point is present.
func Run(argv []string) int { return RunWithCheck(argv, nil) }

// RunWithCheck dispatches argv (including argv[0]) using process stdio.
// A non-nil check handler receives only the arguments after the command name.
func RunWithCheck(argv []string, check func([]string) int) int {
	status := 0
	root := &cobra.Command{
		Use: "ard <command> [args]", SilenceUsage: true, SilenceErrors: true,
		DisableFlagsInUseLine: true,
		RunE:                  func(*cobra.Command, []string) error { return errors.New("expected a command") },
	}
	root.SetOut(os.Stdout)
	root.SetErr(os.Stderr)
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetHelpFunc(func(cmd *cobra.Command, _ []string) { writeHelp(cmd.OutOrStdout(), cmd) })
	root.AddGroup(
		&cobra.Group{ID: "build", Title: "Build and run"},
		&cobra.Group{ID: "deps", Title: "Dependencies"},
		&cobra.Group{ID: "tools", Title: "Tools"},
	)
	root.SetHelpCommand(&cobra.Command{
		Use: "help [command]", Short: "Show help for a command", GroupID: "tools",
		DisableFlagsInUseLine: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			target, extra, err := root.Find(args)
			if err != nil {
				return err
			}
			if len(extra) > 0 {
				return fmt.Errorf("unexpected argument: %s", extra[0])
			}
			return target.Help()
		},
	})
	configure := func(cmd *cobra.Command, path ...string) {
		// The existing handlers own their argument grammar, including run's
		// program arguments. Cobra only consumes a standalone help request.
		cmd.DisableFlagParsing = true
		cmd.DisableFlagsInUseLine = true
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			// Cobra can find a command after an option. Do not reorder options
			// ahead of our command path when handing off unparsed arguments.
			if len(argv) <= len(path) || !slices.Equal(argv[1:1+len(path)], path) {
				return fmt.Errorf("expected command %q before options", strings.Join(path, " "))
			}
			if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
				return cmd.Help()
			}
			if cmd.Name() == "check" && check != nil {
				status = check(args)
			} else {
				commandArgs := append([]string{argv[0]}, path...)
				status = runCommand(append(commandArgs, args...))
			}
			return nil
		}
	}
	deps := &cobra.Command{Use: "deps <fetch|verify>", GroupID: "deps", Short: "Fetch or verify locked dependencies"}
	cache := &cobra.Command{Use: "cache clean [--all]", GroupID: "deps", Short: "Clear cached run binaries"}
	for parent, children := range map[*cobra.Command][]*cobra.Command{
		deps: {
			{Use: "fetch", Short: "Restore locked dependencies into the cache", Example: "  ard deps fetch"},
			{Use: "verify", Short: "Verify cached dependencies against ard.lock", Example: "  ard deps verify"},
		},
		cache: {{Use: "clean [--all]", Short: "Clear cached run binaries", Long: "Clear cached run binaries. Use --all to clear the entire cache.", Example: "  ard cache clean"}},
	} {
		for _, child := range children {
			configure(child, parent.Name(), child.Name())
			parent.AddCommand(child)
		}
	}
	for _, cmd := range []*cobra.Command{
		{Use: "check [--platform <os>/<arch> | --all-platforms] <file.ard>", GroupID: "build", Short: "Type-check a program", Long: "Type-check a program. Use --platform to check one target or --all-platforms to check each distinct platform variant.", Example: "  ard check main.ard\n  ard check --platform linux/amd64 main.ard\n  ard check --all-platforms main.ard"},
		{Use: "run [--race] [--no-source-map] <file.ard> [args...]", GroupID: "build", Short: "Run a program", Example: "  ard run main.ard --verbose"},
		{Use: "build <file.ard> [--out <path>] [--release] [--race] [--no-source-map] [--define <name=value>] [--platform <os>/<arch>]", GroupID: "build", Short: "Build an executable", Long: "Build an executable. Use --release to keep Go debug sections.", Example: "  ard build main.ard --out app"},
		{Use: "test [path] [--filter <pattern>] [--fail-fast] [--race] [--no-source-map]", GroupID: "build", Short: "Run Ard tests", Example: "  ard test --filter parser"},
		{Use: "add <git-source@ref> [as alias]", GroupID: "deps", Short: "Add or update a Git dependency", Example: "  ard add github.com/akonwi/cooper@latest"},
		{Use: "update [alias...]", GroupID: "deps", Short: "Update Git dependencies", Example: "  ard update cooper"},
		{Use: "remove <alias>", GroupID: "deps", Short: "Remove a direct dependency", Example: "  ard remove cooper"},
		deps, cache,
		{Use: "format [--check] <path>", GroupID: "tools", Short: "Format Ard source", Example: "  ard format --check main.ard"},
		{Use: "lsp", GroupID: "tools", Short: "Start the language server", Example: "  ard lsp"},
		{Use: "version", GroupID: "tools", Short: "Print the Ard version", Example: "  ard version"},
	} {
		configure(cmd, cmd.Name())
		root.AddCommand(cmd)
	}
	args := []string{}
	if len(argv) > 0 {
		args = argv[1:]
		if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
			args = args[:1]
		}
	}
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		ReportError(root.ErrOrStderr(), err)
		fmt.Fprintln(root.ErrOrStderr())
		writeHelp(root.ErrOrStderr(), root)
		return 1
	}
	return status
}

func writeHelp(w io.Writer, cmd *cobra.Command) {
	heading := func(text string) string {
		if file, ok := w.(*os.File); ok && ColorEnabled(file) {
			return "\x1b[1m" + text + "\x1b[0m"
		}
		return text
	}
	fmt.Fprintf(w, "%s: %s\n", heading("Usage"), cmd.UseLine())
	if cmd == cmd.Root() {
		for _, group := range cmd.Groups() {
			fmt.Fprintf(w, "\n%s\n", heading(group.Title))
			for _, child := range cmd.Commands() {
				if child.GroupID == group.ID && !child.Hidden {
					fmt.Fprintf(w, "  %-8s %s\n", child.Name(), child.Short)
				}
			}
		}
		fmt.Fprintln(w, "\nRun `ard <command> --help` for options and examples.")
		return
	}
	description := cmd.Long
	if description == "" {
		description = cmd.Short
	}
	fmt.Fprintf(w, "\n%s\n", description)
	if cmd.HasSubCommands() {
		fmt.Fprintf(w, "\n%s\n", heading("Commands"))
		for _, child := range cmd.Commands() {
			fmt.Fprintf(w, "  %-8s %s\n", child.Name(), child.Short)
		}
	}
	if cmd.Example != "" {
		fmt.Fprintf(w, "\n%s\n%s\n", heading("Examples"), cmd.Example)
	}
}

// ColorEnabled reports whether CLI styling is allowed on this output stream.
func ColorEnabled(file *os.File) bool {
	_, noColor := os.LookupEnv("NO_COLOR")
	return !noColor && os.Getenv("CI") == "" && os.Getenv("TERM") != "dumb" && term.IsTerminal(int(file.Fd()))
}

// ReportCheckArgumentError prints a check invocation error and its help hint.
func ReportCheckArgumentError(err error) {
	ReportError(os.Stderr, withCLIHint(err, "run `ard check --help` for usage and examples"))
}
