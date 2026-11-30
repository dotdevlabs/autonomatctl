// Command autonomatctl is the CLI for Autonomat. Its resource commands are
// generated from the pinned OpenAPI contract at startup.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dotdevlabs/ctlkit/pkg/airef"
	"github.com/dotdevlabs/ctlkit/pkg/clierror"
	"github.com/dotdevlabs/ctlkit/pkg/config"
	"github.com/dotdevlabs/ctlkit/pkg/root"
	"github.com/dotdevlabs/ctlkit/pkg/version"

	"github.com/dotdevlabs/autonomatctl/internal/gen"
	"github.com/dotdevlabs/autonomatctl/internal/schema"
	"github.com/dotdevlabs/autonomatctl/internal/spec"
)

const product = "autonomatctl"

// defaultBaseURL is the server address used when neither a context nor
// AUTONOMATCTL_BASE_URL names one.
const defaultBaseURL = "https://autonomat.com"

// renames moves contract operations whose derived command would collide with
// a built-in: GET /schema (getApiSchema) would be "schema", which is the
// offline command reporting the embedded contract.
var renames = map[string][]string{"getApiSchema": {"api-schema", "get"}}

// builtins are the top-level names owned by ctlkit and this package.
var builtins = []string{"auth", "context", "version", "ai", "schema", "help", "completion"}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes the CLI and returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	cmd, err := newRoot()
	if err != nil {
		return clierror.HandleErr(err, stderr)
	}
	cmd.SetArgs(args)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	if err := cmd.Execute(); err != nil {
		return clierror.HandleErr(normalize(err), stderr)
	}
	return 0
}

// normalize maps errors raised by cobra itself to the usage exit code.
func normalize(err error) error {
	if _, ok := err.(*clierror.CLIError); ok {
		return err
	}
	if strings.HasPrefix(err.Error(), "required flag(s)") {
		return clierror.New(clierror.CodeUsage, err.Error(), "see the command's --help")
	}
	if strings.HasPrefix(err.Error(), "unknown command") {
		return clierror.New(clierror.CodeUsage, err.Error(), "run 'autonomatctl ai' for the command reference")
	}
	return err
}

func newRoot() (*cobra.Command, error) {
	sp, err := schema.Spec()
	if err != nil {
		return nil, fmt.Errorf("pinned contract is invalid: %w", err)
	}
	return buildRoot(sp)
}

// rootConfig is the ctlkit root configuration, shared with the build check.
func rootConfig(ver version.Info, cmds []*cobra.Command) root.BuildConfig {
	return root.BuildConfig{
		Product:        product,
		Short:          "CLI for Autonomat, generated from its OpenAPI contract",
		Version:        ver,
		DefaultBaseURL: defaultBaseURL,
		Commands:       cmds,
		Workflows:      workflows(),
	}
}

func buildRoot(sp *spec.Spec) (*cobra.Command, error) {
	ver := version.Current(product)
	ver.Version = sp.Version
	cmds, err := gen.Build(sp, gen.Config{Reserved: builtins, Renames: renames, Version: ver.Version})
	if err != nil {
		return nil, fmt.Errorf("cannot generate commands from the contract: %w", err)
	}
	cmd := root.New(rootConfig(ver, append(cmds, schema.NewCmd())))
	for _, child := range cmd.Commands() {
		if child.Name() == "version" {
			child.RunE = func(c *cobra.Command, _ []string) error {
				asJSON, err := c.Flags().GetBool("json")
				if err != nil {
					return err
				}
				if asJSON {
					return json.NewEncoder(c.OutOrStdout()).Encode(ver)
				}
				_, err = fmt.Fprintf(c.OutOrStdout(), "%s version %s (commit %s, built %s)\n", ver.Product, ver.Version, ver.Commit, ver.Date)
				return err
			}
		}
	}
	if f := cmd.PersistentFlags().Lookup("json"); f != nil {
		f.Usage = "Print the raw JSON:API response document (errors body on failure)"
	}
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return clierror.New(clierror.CodeUsage, err.Error(), "see '"+c.CommandPath()+" --help'")
	})

	prev := cmd.PersistentPreRunE
	cmd.PersistentPreRunE = func(c *cobra.Command, args []string) error {
		if offline(c) {
			return nil
		}
		return prev(c, args)
	}

	return cmd, nil
}

// offline reports commands that need no API context: groups only print help,
// schema and ai read the embedded contract.
func offline(c *cobra.Command) bool {
	if c.HasSubCommands() {
		return true
	}
	for p := c; p != nil; p = p.Parent() {
		switch p.Name() {
		case "schema", "help", "completion", "__complete":
			return true
		}
	}
	return config.SkipContextResolution(c)
}

func workflows() []airef.Workflow {
	return []airef.Workflow{
		{
			Name:        "Triage work items",
			Description: "List open work items as JSON, then read one in full.",
			Steps: []string{
				`autonomatctl work-items list --q 'status:open' --json`,
				`autonomatctl work-items get "$WORK_ITEM_ID" --json`,
			},
		},
		{
			Name:        "Create a work item and start an execution",
			Description: "Create a work item, then create an execution for it. The work item id is in data.id of the first response.",
			Steps: []string{
				`autonomatctl work-items create --item_type report --title "Quarterly review" --product_id "$PRODUCT_ID" --workable_type initiatives --workable_id "$INITIATIVE_ID" --responsible_agent_id "$AGENT_ID" --current_state_evidence "Quarterly figures are available" --desired_outcome "Publish a reviewed quarterly report" --acceptance_criteria "Include reconciled totals" --verification "Compare totals with the ledger" --description "Queue the review now that the ledger is closed" --json`,
				`autonomatctl work-items executions create "$WORK_ITEM_ID" --description "Queue an execution to review the quarterly figures" --json`,
			},
		},
		{
			Name:        "Read every page of a collection",
			Description: "List commands return one page; --all follows links.next (the CLI never builds page URLs) and merges the pages into one document.",
			Steps: []string{
				`autonomatctl work-items list --all --json`,
			},
		},
		{
			Name:        "Preview a write",
			Description: "--dry-run prints the method, URL and body with the token redacted, without sending a request.",
			Steps: []string{
				`autonomatctl work-items executions create "$WORK_ITEM_ID" --description "Queue an execution to review the quarterly figures" --dry-run`,
			},
		},
		{
			Name:        "Run as an agent with an execution-scoped token",
			Description: "Read the execution and submit its final result with the target execution's token. Work and prepare executions require --item_outcome. Verify executions omit it.",
			Steps: []string{
				`AUTONOMATCTL_TOKEN="$EXECUTION_TOKEN" autonomatctl executions get "$EXECUTION_ID" --json`,
				`AUTONOMATCTL_TOKEN="$EXECUTION_TOKEN" autonomatctl executions result create "$EXECUTION_ID" --answer 'The review is complete.' --json`,
			},
		},
		{
			Name:        "Check which contract this binary speaks",
			Description: "Prints the pinned API contract version and the commit it was synced from.",
			Steps: []string{
				`autonomatctl schema --json`,
			},
		},
	}
}
