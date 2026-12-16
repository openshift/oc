package release

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/spf13/cobra"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	kcmdutil "k8s.io/kubectl/pkg/cmd/util"
	"k8s.io/kubectl/pkg/util/templates"

	imageapi "github.com/openshift/api/image/v1"
	imagereference "github.com/openshift/library-go/pkg/image/reference"
	"github.com/openshift/library-go/pkg/image/registryclient"
	"github.com/openshift/oc/pkg/cli/image/imagesource"
	imagemanifest "github.com/openshift/oc/pkg/cli/image/manifest"
	"github.com/openshift/oc/pkg/cli/image/strategy"
)

// NewVerify checks that the images referenced by a release payload are present in a mirror.
func NewVerify(_ kcmdutil.Factory, streams genericiooptions.IOStreams) *cobra.Command {
	o := NewVerifyOptions(streams)
	cmd := &cobra.Command{
		Use:   "verify IMAGE",
		Short: "Check that a mirrored release contains its payload images",
		Long: templates.LongDesc(`
			Check that every image referenced by a release payload can be read from a mirror.

			The command reads the release image and asks the mirror for each component digest.
			When every manifest is present it prints a success line. When a digest is missing
			or cannot be read, it prints that image and the registry error.

			This is a check to run before a disconnected installation or update. It does not
			start an installation or an update, and it does not pull the images onto cluster
			nodes. Signature verification of the release image remains on 'oc adm release info --verify'.

			Use --to when every payload image was copied into one repository, which is the layout
			produced by 'oc adm release mirror --to'. Use --mapping when each upstream repository
			was copied to its own mirror repository. A repository omitted from --mapping is
			reported missing unless --to, --idms-file, or --icsp-file provides its location.
			Use --idms-file to follow an ImageDigestMirrorSet instead of rewriting the pull specs.
		`),
		Example: templates.Examples(`
			# Check a release that was mirrored into one repository
			oc adm release verify registry.example.com/ocp4/openshift4@sha256:<digest> \
				--to registry.example.com/ocp4/openshift4

			# Check a release through an ImageDigestMirrorSet file
			oc adm release verify quay.io/openshift-release-dev/ocp-release@sha256:<digest> \
				--idms-file mirror.yaml
		`),
		Run: func(cmd *cobra.Command, args []string) {
			kcmdutil.CheckErr(o.Complete(args))
			kcmdutil.CheckErr(o.Validate())
			kcmdutil.CheckErr(o.Run(cmd.Context()))
		},
	}
	flags := cmd.Flags()
	o.SecurityOptions.Bind(flags)
	o.ParallelOptions.Bind(flags)
	flags.StringVar(&o.To, "to", o.To, "Repository that holds every payload image by digest. The digest from the release is kept.")
	flags.StringVar(&o.MappingFile, "mapping", o.MappingFile, "File of source=dest repository lines. A match is used instead of --to.")
	flags.StringVar(&o.ICSPFile, "icsp-file", o.ICSPFile, "Path to an ImageContentSourcePolicy file. If set, data from this file will be used to find alternative locations for images.")
	// The flag was registered immediately above. MarkDeprecated fails only when
	// that name is unknown, which is a programming error in this constructor.
	if err := flags.MarkDeprecated("icsp-file", "support for it will be removed in a future release. Use --idms-file instead."); err != nil {
		panic(err)
	}
	flags.StringVar(&o.IDMSFile, "idms-file", o.IDMSFile, "Path to an ImageDigestMirrorSet file. If set, data from this file will be used to find alternative locations for images. Mirrors will be tried first.")
	return cmd
}

// NewVerifyOptions returns verify options with the same registry parallelism as release info.
func NewVerifyOptions(streams genericiooptions.IOStreams) *VerifyOptions {
	return &VerifyOptions{
		IOStreams:       streams,
		ParallelOptions: imagemanifest.ParallelOptions{MaxPerRegistry: 4},
	}
}

// VerifyOptions checks a release payload against a mirror.
type VerifyOptions struct {
	genericiooptions.IOStreams

	SecurityOptions imagemanifest.SecurityOptions
	ParallelOptions imagemanifest.ParallelOptions

	Image       string
	To          string
	MappingFile string
	ICSPFile    string
	IDMSFile    string

	mappings []repositoryMapping
}

type repositoryMapping struct {
	Source string
	Dest   string
}

type verifyProbe struct {
	label   string
	digest  string
	ref     imagesource.TypedImageReference
	located bool
}

// verifyProbeIdentity is the deduplication key for one mirror read.
// ref is the repository and digest that will be requested.
// located reports whether a mapping or --to named that repository.
// That choice also selects the client: a located reference is read directly,
// and an unlocated reference is resolved through IDMS or ICSP.
type verifyProbeIdentity struct {
	ref     string
	located bool
}

type verifyResult struct {
	verifyProbe
	err error
}

func (o *VerifyOptions) Complete(args []string) (err error) {
	if len(args) != 1 {
		return fmt.Errorf("verify expects one argument, the release image pull spec")
	}
	o.Image = args[0]
	if o.MappingFile == "" {
		return nil
	}
	f, err := os.Open(o.MappingFile)
	if err != nil {
		return err
	}
	defer func() {
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
	}()
	o.mappings, err = parseRepositoryMappings(f)
	return err
}

func (o *VerifyOptions) Validate() error {
	if o.Image == "" {
		return fmt.Errorf("a release image is required")
	}
	if o.To == "" && len(o.mappings) == 0 && o.IDMSFile == "" && o.ICSPFile == "" {
		return fmt.Errorf("set --to, --mapping, or --idms-file so the mirror location is known")
	}
	if o.ICSPFile != "" && o.IDMSFile != "" {
		return fmt.Errorf("icsp-file and idms-file are mutually exclusive")
	}
	if o.ParallelOptions.MaxPerRegistry < 1 {
		return fmt.Errorf("max-per-registry must be at least 1")
	}
	if o.To != "" {
		ref, err := imagereference.Parse(strings.TrimRight(o.To, "/"))
		if err != nil {
			return fmt.Errorf("--to: %v", err)
		}
		if ref.ID != "" || ref.Tag != "" {
			return fmt.Errorf("--to must be a repository without a tag or digest")
		}
	}
	return nil
}

func (o *VerifyOptions) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	info := NewInfoOptions(o.IOStreams)
	info.SecurityOptions = o.SecurityOptions
	info.ICSPFile = o.ICSPFile
	info.IDMSFile = o.IDMSFile
	info.ParallelOptions = o.ParallelOptions

	release, err := info.LoadReleaseInfo(o.Image, false)
	if err != nil {
		return err
	}
	probes, err := planVerifyProbes(release.References, o.To, o.mappings)
	if err != nil {
		return err
	}
	pending, results := applyUnmappedMappingFailures(probes, o.mappingOnly())
	if len(pending) > 0 {
		base, err := o.SecurityOptions.Context()
		if err != nil {
			return err
		}
		direct, mirrored := verifyRegistryContexts(base, o.IDMSFile, o.ICSPFile)
		results = append(results, probeReleaseImages(ctx, pending, direct, mirrored, o.SecurityOptions.Insecure, o.ParallelOptions.MaxPerRegistry)...)
	}
	missing, lines := formatVerifyResults(results, verifyDestination(o.To, o.mappings))
	for _, line := range lines {
		if _, err := fmt.Fprintln(o.Out, line); err != nil {
			return err
		}
	}
	if missing > 0 {
		return fmt.Errorf("%s", lines[len(lines)-1])
	}
	return nil
}

func planVerifyProbes(is *imageapi.ImageStream, to string, mappings []repositoryMapping) ([]verifyProbe, error) {
	if is == nil {
		return nil, fmt.Errorf("release image did not contain an image-references file")
	}
	// Merge components only when they request the same repository and digest
	// through the same client. A mapped image and an unmapped image can name
	// that same reference; keeping the first component's eligibility would
	// drop the mapped check or accept the unmapped image.
	byProbe := map[verifyProbeIdentity]int{}
	var probes []verifyProbe
	for _, tag := range is.Spec.Tags {
		if tag.From == nil || tag.From.Kind != "DockerImage" {
			continue
		}
		src, err := imagereference.Parse(tag.From.Name)
		if err != nil {
			return nil, fmt.Errorf("component %s: %v", tag.Name, err)
		}
		rewritten, located, err := rewriteReleaseImage(src, to, mappings)
		if err != nil {
			return nil, fmt.Errorf("component %s: %v", tag.Name, err)
		}
		parsed, err := imagesource.ParseReference(rewritten.Exact())
		if err != nil {
			return nil, fmt.Errorf("component %s: %v", tag.Name, err)
		}
		identity := verifyProbeIdentity{
			ref:     parsed.String(),
			located: located,
		}
		if i, ok := byProbe[identity]; ok {
			probes[i].label = probes[i].label + ", " + tag.Name
			continue
		}
		byProbe[identity] = len(probes)
		probes = append(probes, verifyProbe{
			label:   tag.Name,
			digest:  src.ID,
			ref:     parsed,
			located: identity.located,
		})
	}
	if len(probes) == 0 {
		return nil, fmt.Errorf("release image listed no component images")
	}
	return probes, nil
}

func rewriteReleaseImage(src imagereference.DockerImageReference, to string, mappings []repositoryMapping) (imagereference.DockerImageReference, bool, error) {
	if src.ID == "" {
		return src, false, fmt.Errorf("pull spec %s is not digest-pinned", src.Exact())
	}
	sourceRepo := repositoryPath(src)
	if dest, ok := matchRepositoryMapping(sourceRepo, mappings); ok {
		ref, err := referenceWithDigest(dest, src.ID)
		return ref, true, err
	}
	if to != "" {
		ref, err := referenceWithDigest(strings.TrimRight(to, "/"), src.ID)
		return ref, true, err
	}
	// Leave the upstream reference for an IDMS or ICSP file to resolve.
	// Mapping-only mode must not read this reference and call it a mirror hit.
	return src, false, nil
}

// mappingOnly reports whether --mapping is the only mirror location.
// --to, --idms-file, and --icsp-file can still place a repository the mapping missed.
func (o *VerifyOptions) mappingOnly() bool {
	return len(o.mappings) > 0 && o.To == "" && o.IDMSFile == "" && o.ICSPFile == ""
}

func applyUnmappedMappingFailures(probes []verifyProbe, mappingOnly bool) ([]verifyProbe, []verifyResult) {
	pending := make([]verifyProbe, 0, len(probes))
	var failed []verifyResult
	for _, probe := range probes {
		if err := unmappedRepositoryError(probe, mappingOnly); err != nil {
			failed = append(failed, verifyResult{verifyProbe: probe, err: err})
			continue
		}
		pending = append(pending, probe)
	}
	return pending, failed
}

func unmappedRepositoryError(probe verifyProbe, mappingOnly bool) error {
	if !mappingOnly || probe.located {
		return nil
	}
	return fmt.Errorf("no mapping for repository %s", repositoryPath(probe.ref.Ref))
}

func repositoryPath(ref imagereference.DockerImageReference) string {
	ref.Tag = ""
	ref.ID = ""
	return ref.Exact()
}

func referenceWithDigest(repo, digest string) (imagereference.DockerImageReference, error) {
	parsed, err := imagereference.Parse(repo)
	if err != nil {
		return imagereference.DockerImageReference{}, err
	}
	if parsed.ID != "" || parsed.Tag != "" {
		return imagereference.DockerImageReference{}, fmt.Errorf("mirror repository %s must not include a tag or digest", repo)
	}
	parsed.ID = digest
	return parsed, nil
}

func matchRepositoryMapping(repo string, mappings []repositoryMapping) (string, bool) {
	best := -1
	dest := ""
	for _, mapping := range mappings {
		if repo != mapping.Source && !strings.HasPrefix(repo, mapping.Source+"/") {
			continue
		}
		if len(mapping.Source) > best {
			best = len(mapping.Source)
			dest = mapping.Dest
		}
	}
	return dest, best >= 0
}

func parseRepositoryMappings(r io.Reader) ([]repositoryMapping, error) {
	var mappings []repositoryMapping
	scanner := bufio.NewScanner(r)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		source, dest, ok := strings.Cut(line, "=")
		source = strings.TrimRight(strings.TrimSpace(source), "/")
		dest = strings.TrimRight(strings.TrimSpace(dest), "/")
		if !ok || source == "" || dest == "" {
			return nil, fmt.Errorf("mapping line %d must be source=dest", lineNo)
		}
		mappings = append(mappings, repositoryMapping{Source: source, Dest: dest})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(mappings) == 0 {
		return nil, fmt.Errorf("mapping file contained no source=dest lines")
	}
	return mappings, nil
}

func verifyDestination(to string, mappings []repositoryMapping) string {
	if to != "" && len(mappings) == 0 {
		return strings.TrimRight(to, "/")
	}
	return ""
}

func verifySummary(present, missing int, destination string) string {
	if missing == 0 {
		images := "images"
		if present == 1 {
			images = "image"
		}
		if destination == "" {
			return fmt.Sprintf("All %d release %s are present in the mirror.", present, images)
		}
		return fmt.Sprintf("All %d release %s are present in %s.", present, images, destination)
	}
	return fmt.Sprintf("%d present, %d missing.", present, missing)
}

func probeReleaseImages(ctx context.Context, probes []verifyProbe, direct, mirrored *registryclient.Context, insecure bool, parallel int) []verifyResult {
	if parallel < 1 {
		parallel = 1
	}
	results := make([]verifyResult, len(probes))
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, probe := range probes {
		wg.Add(1)
		go func(i int, probe verifyProbe) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			// A mapping or --to already put the digest at this reference, so read
			// that repository directly. An unlocated reference still names the
			// upstream repository and is resolved through the mirror file.
			regCtx := direct
			if !probe.located {
				regCtx = mirrored
			}
			results[i] = verifyResult{verifyProbe: probe, err: probeManifest(ctx, regCtx, insecure, probe.ref)}
		}(i, probe)
	}
	wg.Wait()
	return results
}

func probeManifest(ctx context.Context, regCtx *registryclient.Context, insecure bool, ref imagesource.TypedImageReference) error {
	repo, err := (&imagesource.Options{
		Insecure:        insecure,
		RegistryContext: regCtx,
	}).Repository(ctx, ref)
	if err != nil {
		return fmt.Errorf("unable to connect to image repository %s: %v", ref, err)
	}
	manifests, _, _, err := imagemanifest.AllManifests(ctx, ref.Ref, repo)
	if err != nil {
		if imagemanifest.IsImageForbidden(err) {
			return fmt.Errorf("image %q does not exist or you do not have permission to access the repository", ref)
		}
		if imagemanifest.IsImageNotFound(err) {
			return fmt.Errorf("image %q not found: %s", ref, err.Error())
		}
		return fmt.Errorf("unable to read image %s: %v", ref, err)
	}
	if len(manifests) == 0 {
		return fmt.Errorf("image %q not found", ref)
	}
	return nil
}

func formatVerifyResults(results []verifyResult, destination string) (int, []string) {
	sorted := append([]verifyResult(nil), results...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].label == sorted[j].label {
			return sorted[i].ref.String() < sorted[j].ref.String()
		}
		return sorted[i].label < sorted[j].label
	})
	missing := 0
	lines := make([]string, 0, len(sorted)+1)
	for _, result := range sorted {
		if result.err != nil {
			missing++
			lines = append(lines, fmt.Sprintf("FAIL  %s  %s  %s", result.label, result.digest, firstVerifyLine(result.err.Error())))
			continue
		}
		lines = append(lines, fmt.Sprintf("PASS  %s  %s", result.label, result.digest))
	}
	lines = append(lines, verifySummary(len(results)-missing, missing, destination))
	return missing, lines
}

// verifyRegistryContexts returns a client for pull specs that already name a mirror
// and a client for specs that still name the upstream repository.
//
// Reading the release image attaches an IDMS or ICSP strategy to the shared
// context, and WithAlternateBlobSourceStrategy updates that same context.
// A copied direct client keeps --to and --mapping reads on the repository
// they were rewritten to. The mirror client drops the upstream repository so
// a digest served only from upstream is not reported as present in the mirror.
func verifyRegistryContexts(base *registryclient.Context, idmsFile, icspFile string) (direct, mirrored *registryclient.Context) {
	direct = base.Copy()
	mirrored = direct
	switch {
	case idmsFile != "":
		mirrored = base.Copy().WithAlternateBlobSourceStrategy(mirrorOnlyStrategy{inner: strategy.NewIDMSExplicitStrategy(idmsFile)})
	case icspFile != "":
		mirrored = base.Copy().WithAlternateBlobSourceStrategy(mirrorOnlyStrategy{inner: strategy.NewICSPExplicitStrategy(icspFile)})
	}
	return direct, mirrored
}

// mirrorOnlyStrategy drops the upstream repository from an alternate-source list.
// An empty list is returned as an error because the registry client treats an
// empty alternate list as "read the original repository".
type mirrorOnlyStrategy struct {
	inner registryclient.AlternateBlobSourceStrategy
}

var _ registryclient.AlternateBlobSourceStrategy = mirrorOnlyStrategy{}

func (s mirrorOnlyStrategy) FirstRequest(ctx context.Context, locator imagereference.DockerImageReference) ([]imagereference.DockerImageReference, error) {
	alternates, err := s.inner.FirstRequest(ctx, locator)
	if err != nil {
		return nil, err
	}
	return mirrorsOnly(locator, alternates)
}

func (s mirrorOnlyStrategy) OnFailure(ctx context.Context, locator imagereference.DockerImageReference) ([]imagereference.DockerImageReference, error) {
	alternates, err := s.inner.OnFailure(ctx, locator)
	if err != nil {
		return nil, err
	}
	return mirrorsOnly(locator, alternates)
}

func mirrorsOnly(locator imagereference.DockerImageReference, alternates []imagereference.DockerImageReference) ([]imagereference.DockerImageReference, error) {
	source := locator.AsRepository().AsV2()
	mirrors := make([]imagereference.DockerImageReference, 0, len(alternates))
	for _, alt := range alternates {
		if alt.AsRepository().AsV2() == source {
			continue
		}
		mirrors = append(mirrors, alt)
	}
	if len(mirrors) == 0 {
		return nil, fmt.Errorf("no mirror location found for %s", locator.Exact())
	}
	return mirrors, nil
}

func firstVerifyLine(message string) string {
	for _, line := range strings.Split(message, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return line
		}
	}
	return message
}
