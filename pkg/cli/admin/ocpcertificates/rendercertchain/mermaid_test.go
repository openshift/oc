package rendercertchain

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

var update = flag.Bool("update", false, "rewrite the mermaid golden files")

func TestRenderMermaidGolden(t *testing.T) {
	for _, view := range []View{ViewChain, ViewHistory, ViewCombined} {
		t.Run(string(view), func(t *testing.T) {
			g := BuildGraph(rotationInProgressSnapshot(), view)

			var buf bytes.Buffer
			if err := RenderMermaid(&buf, g, view, true); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			golden := filepath.Join("testdata", "golden", "rotation-in-progress."+string(view)+".mmd")
			if *update {
				if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if err := os.WriteFile(golden, buf.Bytes(), 0o644); err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			}

			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("unexpected error (run 'go test ./... -run TestRenderMermaidGolden -update' to create): %v", err)
			}
			if diff := cmp.Diff(string(want), buf.String()); diff != "" {
				t.Errorf("unexpected mermaid output (-want +got):\n%s", diff)
			}
		})
	}
}

func TestRenderMermaidColors(t *testing.T) {
	g := BuildGraph(rotationInProgressSnapshot(), ViewCombined)
	var buf bytes.Buffer
	if err := RenderMermaid(&buf, g, ViewCombined, true); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := buf.String()

	// The feature description fixes these four values.
	for _, color := range []string{"#000000", "#E69F00", "#56B4E9", "#009E73"} {
		if !strings.Contains(out, color) {
			t.Errorf("rendered output is missing required color %s", color)
		}
	}
}

func TestRenderMermaidLayers(t *testing.T) {
	for _, view := range []View{ViewChain, ViewHistory, ViewCombined} {
		t.Run(string(view), func(t *testing.T) {
			g := BuildGraph(rotationInProgressSnapshot(), view)
			var buf bytes.Buffer
			if err := RenderMermaid(&buf, g, view, true); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			out := buf.String()

			// A band is emitted exactly when the graph holds a node of that
			// kind. The history view has no ConfigMap, because a ConfigMap
			// has no observed instances, so its band must be absent there.
			for _, l := range pkiLayers {
				populated := false
				for _, n := range g.Nodes {
					if layerOfKind[n.Kind] == l.id {
						populated = true
						break
					}
				}
				decl := fmt.Sprintf("subgraph %s[%q]", l.id, l.title)
				if got := strings.Contains(out, decl); got != populated {
					t.Errorf("layer %s: declared=%v, want %v in:\n%s", l.id, got, populated, out)
				}
			}

			// Invisible edges pin the band order, following pkiLayers rather
			// than a copy of it, so reordering the table reorders the bands.
			// Without the pins dagre ranks the clusters to shorten edges and
			// the grouping is lost.
			var ranked []string
			for _, l := range pkiLayers {
				if !l.ranked {
					continue
				}
				for _, n := range g.Nodes {
					if layerOfKind[n.Kind] == l.id {
						ranked = append(ranked, l.id)
						break
					}
				}
			}
			if len(ranked) < 2 {
				t.Fatalf("fixture should populate at least two ranked layers, got %v", ranked)
			}
			for i := 1; i < len(ranked); i++ {
				want := ranked[i-1] + " ~~~ " + ranked[i]
				if !strings.Contains(out, want) {
					t.Errorf("missing rank pin %q in:\n%s", want, out)
				}
			}

			// The external band must stay unpinned so a ConfigMap shares the
			// signers' rank instead of forcing an extra one.
			if strings.Contains(out, "~~~ pki_layer_external") {
				t.Errorf("external layer should not be rank-pinned:\n%s", out)
			}

			// The legend is pinned below the last band rather than being left
			// to land in the middle of the flow.
			legendPin := ranked[len(ranked)-1] + " ~~~ pki_legend"
			if !strings.Contains(out, legendPin) {
				t.Errorf("expected the legend pinned after the last layer (%q):\n%s", legendPin, out)
			}

			// Mermaid otherwise fills each subgraph from its own palette,
			// which collides with the Okabe-Ito stage colors.
			for _, id := range ranked {
				if !strings.Contains(out, "style "+id+" "+layerStyle) {
					t.Errorf("expected neutral styling for layer %s:\n%s", id, out)
				}
			}
			for _, grp := range g.Groups {
				if !strings.Contains(out, "style "+grp.ID+" "+groupStyle) {
					t.Errorf("expected neutral styling for group %s:\n%s", grp.ID, out)
				}
			}
		})
	}
}

func TestRenderMermaidEmpty(t *testing.T) {
	g := BuildGraph(&Snapshot{}, ViewChain)
	var buf bytes.Buffer
	if err := RenderMermaid(&buf, g, ViewChain, false); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(buf.String(), "no pki.openshift.io/v1 resources observed") {
		t.Errorf("expected an explanatory placeholder node, got:\n%s", buf.String())
	}
}

func TestEscape(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "plain", want: "plain"},
		{in: `says "hi"`, want: "says #quot;hi#quot;"},
		{in: "a|b", want: "a#124;b"},
		{in: "line\nbreak", want: "line break"},
	}
	for _, tc := range tests {
		if got := escape(tc.in); got != tc.want {
			t.Errorf("escape(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
