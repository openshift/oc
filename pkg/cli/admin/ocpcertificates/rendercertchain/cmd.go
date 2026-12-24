package rendercertchain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	kcmdutil "k8s.io/kubectl/pkg/cmd/util"
	"k8s.io/kubectl/pkg/util/templates"

	pkiv1client "github.com/openshift/client-go/pki/clientset/versioned/typed/pki/v1"
)

const (
	outputMermaid = "mermaid"
	outputJSON    = "json"
)

var (
	renderCertChainLong = templates.LongDesc(`
		Render the cluster certificate chain and its rotation state as a mermaid diagram.

		The diagram is built entirely from the pki.openshift.io/v1 observation API:
		SigningCertificateDefinition, CABundleDefinition and LeafCertificateDefinition
		describe the chain, and the SigningCertificate, CABundle and LeafCertificate
		instances record what has actually been published. Those resources only exist
		when the ClusterWideCertRotation feature gate is enabled.

		Nodes are colored by rotation stage:

		* black: the first material ever published for a definition; never rotated
		* orange: an earlier rotation that has since been superseded
		* blue: the current material of a definition that has rotated, with at least
		  one observable downstream that has not absorbed it yet
		* green: the current material of a definition that has rotated, with every
		  observable downstream caught up
		* grey: declared in a definition but never observed

		A thick outline marks a node that needs attention: a reported problem condition,
		an ordinal that was allocated but never materialized, or a first issuance that
		never propagated.

		A certificate that a CABundle carries but that nothing accounts for is drawn
		as its own grey node. It means the bundle is trusted without an identifiable
		origin, which can equally be a controller that has not caught up yet.

		Green means the operator published the new material and the resources that
		observe it agree. It does not mean peer consumers reloaded their trust:
		pki.openshift.io/v1 does not model consumers, so consumer adoption cannot be
		confirmed from this diagram.

		A whole cluster is a large diagram. A default installation renders roughly
		fifty nodes, laid out as one wide row per kind: readable in a viewer that
		scrolls and zooms, unwieldy as a single fixed-size image. Note that
		--selector does not help here on a default installation, because the
		pki.openshift.io/v1 objects an OpenShift cluster creates carry no labels;
		it is useful only against objects that something has labelled.

		This command is a prototype. Its flags and its output are expected to change.
	`)

	renderCertChainExample = templates.Examples(`
		# Render the certificate chain of the current cluster
		oc adm ocp-certificates render-cert-chain

		# Render every observed rotation rather than the chain
		oc adm ocp-certificates render-cert-chain --view=history

		# Render the chain and the rotation history together
		oc adm ocp-certificates render-cert-chain --view=combined

		# Render from a directory of captured manifests instead of a live cluster
		oc adm ocp-certificates render-cert-chain --from=./pki-dump

		# Emit the underlying graph for further processing
		oc adm ocp-certificates render-cert-chain -o json

		# Write a diagram that can be pasted into a Markdown file or an issue
		oc adm ocp-certificates render-cert-chain > cert-chain.mmd
	`)
)

// RenderCertChainOptions holds the state for 'oc adm ocp-certificates render-cert-chain'.
type RenderCertChainOptions struct {
	genericiooptions.IOStreams

	// ViewName selects the layer to render: chain, history or combined.
	ViewName string
	// Output selects the serialization: mermaid or json.
	Output string
	// Selector restricts the listed objects by label. Cluster source only.
	Selector string
	// From reads manifests from a file or directory instead of a cluster.
	From string
	// NoLegend suppresses the legend subgraph.
	NoLegend bool

	view   View
	client pkiv1client.PkiV1Interface
}

// NewRenderCertChainOptions returns options with the documented defaults.
func NewRenderCertChainOptions(streams genericiooptions.IOStreams) *RenderCertChainOptions {
	return &RenderCertChainOptions{
		IOStreams: streams,
		ViewName:  string(ViewChain),
		Output:    outputMermaid,
	}
}

// NewCmdRenderCertChain returns the 'render-cert-chain' command.
func NewCmdRenderCertChain(f kcmdutil.Factory, streams genericiooptions.IOStreams) *cobra.Command {
	o := NewRenderCertChainOptions(streams)

	cmd := &cobra.Command{
		Use:     "render-cert-chain",
		Short:   "Render the certificate chain and rotation state as a mermaid diagram",
		Long:    renderCertChainLong,
		Example: renderCertChainExample,
		Args:    cobra.NoArgs,
		// Hidden because this command is a prototype whose flags and output are
		// still expected to change, while the command group it lives in carries
		// oc's usual backwards-compatibility guarantee. Keeping it out of the
		// advertised surface avoids committing to --view and -o vocabularies
		// that have not yet been exercised against a live cluster. Unhide once
		// the pki.openshift.io/v1 producers have shipped and the output has
		// settled.
		Hidden: true,
		Run: func(cmd *cobra.Command, args []string) {
			kcmdutil.CheckErr(o.Complete(f, cmd, args))
			kcmdutil.CheckErr(o.Validate())
			kcmdutil.CheckErr(o.Run(cmd.Context()))
		},
	}

	cmd.Flags().StringVar(&o.ViewName, "view", o.ViewName,
		"Which layer to render: chain (the definitions), history (every observed rotation), or combined.")
	cmd.Flags().StringVarP(&o.Output, "output", "o", o.Output,
		"Output format. One of: mermaid, json.")
	cmd.Flags().StringVarP(&o.Selector, "selector", "l", o.Selector,
		"Selector (label query) to filter the pki.openshift.io/v1 resources that are read from the cluster.")
	cmd.Flags().StringVar(&o.From, "from", o.From,
		"Read pki.openshift.io/v1 manifests from this file or directory instead of from a cluster.")
	cmd.Flags().BoolVar(&o.NoLegend, "no-legend", o.NoLegend,
		"Omit the legend from the rendered diagram.")

	return cmd
}

// Complete fills in defaults and builds the client when a cluster is the source.
func (o *RenderCertChainOptions) Complete(f kcmdutil.Factory, cmd *cobra.Command, args []string) error {
	o.ViewName = strings.ToLower(strings.TrimSpace(o.ViewName))
	o.Output = strings.ToLower(strings.TrimSpace(o.Output))
	o.view = View(o.ViewName)

	if o.From != "" {
		return nil
	}

	config, err := f.ToRESTConfig()
	if err != nil {
		return err
	}
	client, err := pkiv1client.NewForConfig(config)
	if err != nil {
		return err
	}
	o.client = client
	return nil
}

// Validate rejects flag combinations the command cannot honor.
func (o *RenderCertChainOptions) Validate() error {
	switch o.view {
	case ViewChain, ViewHistory, ViewCombined:
	default:
		return fmt.Errorf("invalid --view %q: must be one of chain, history, combined", o.ViewName)
	}

	switch o.Output {
	case outputMermaid, outputJSON:
	default:
		return fmt.Errorf("invalid --output %q: must be one of mermaid, json", o.Output)
	}

	if o.From != "" && o.Selector != "" {
		return fmt.Errorf("--selector cannot be used with --from: label filtering happens server side")
	}

	if o.From == "" && o.client == nil {
		return fmt.Errorf("no client available and no --from path given")
	}

	return nil
}

// Run reads the observation API, derives the rotation state, and writes the diagram.
func (o *RenderCertChainOptions) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	var snapshot *Snapshot
	var err error
	if o.From != "" {
		snapshot, err = LoadFromPath(o.From)
	} else {
		snapshot, err = LoadFromCluster(ctx, o.client, o.Selector)
		if err != nil && (apierrors.IsNotFound(err) || meta.IsNoMatchError(err)) {
			return fmt.Errorf("the pki.openshift.io/v1 API is not served by this cluster; "+
				"it requires the ClusterWideCertRotation feature gate: %w", err)
		}
	}
	if err != nil {
		return err
	}

	if snapshot.IsEmpty() {
		fmt.Fprintln(o.ErrOut, "warning: no pki.openshift.io/v1 resources were found; the diagram will be empty")
	}

	graph := BuildGraph(snapshot, o.view)
	for _, w := range graph.Warnings {
		fmt.Fprintf(o.ErrOut, "warning: %s\n", w)
	}

	if o.Output == outputJSON {
		encoder := json.NewEncoder(o.Out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(graph)
	}

	return RenderMermaid(o.Out, graph, o.view, !o.NoLegend)
}
