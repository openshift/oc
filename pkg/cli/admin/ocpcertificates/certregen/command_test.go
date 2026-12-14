package certregen

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/spf13/cobra"

	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/genericiooptions"
)

// TestRegenerateCommandExamples pins the help examples of the regenerate
// commands so that they keep referencing secrets that actually exist in a
// cluster. The examples are copied into the generated oc adm CLI reference,
// so a wrong secret name here propagates into the product documentation.
func TestRegenerateCommandExamples(t *testing.T) {
	tests := []struct {
		name        string
		newCmd      func(genericclioptions.RESTClientGetter, genericiooptions.IOStreams) *cobra.Command
		wantExample string
	}{
		{
			name:   "regenerate-top-level targets the load balancer serving signer secret",
			newCmd: NewCmdRegenerateTopLevel,
			wantExample: "  # Regenerate the signing certificate contained in a particular secret\n" +
				"  oc adm ocp-certificates regenerate-top-level -n openshift-kube-apiserver-operator secret/loadbalancer-serving-signer",
		},
		{
			name:   "regenerate-leaf targets the kube-controller-manager client certificate secret",
			newCmd: NewCmdRegenerateLeaves,
			wantExample: "  # Regenerate a leaf certificate contained in a particular secret\n" +
				"  oc adm ocp-certificates regenerate-leaf -n openshift-config-managed secret/kube-controller-manager-client-cert-key",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The RESTClientGetter is only used when the command runs, so it
			// can be nil when inspecting the command definition.
			cmd := tt.newCmd(nil, genericiooptions.NewTestIOStreamsDiscard())
			if diff := cmp.Diff(tt.wantExample, cmd.Example); diff != "" {
				t.Errorf("unexpected example (-want +got):\n%s", diff)
			}
		})
	}
}
