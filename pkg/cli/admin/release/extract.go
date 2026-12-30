package release

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"

	digest "github.com/opencontainers/go-digest"
	"github.com/spf13/cobra"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/client-go/rest"
	kcmdutil "k8s.io/kubectl/pkg/cmd/util"
	"k8s.io/kubectl/pkg/util/templates"

	imagev1 "github.com/openshift/api/image/v1"
	"github.com/openshift/library-go/pkg/image/dockerv1client"
	"github.com/openshift/library-go/pkg/manifest"
	"github.com/openshift/oc/pkg/cli/image/extract"
	"github.com/openshift/oc/pkg/cli/image/imagesource"
	imagemanifest "github.com/openshift/oc/pkg/cli/image/manifest"
	"github.com/openshift/oc/pkg/cli/image/workqueue"
)

var (
	credentialsRequestGVK = schema.GroupVersionKind{Group: "cloudcredential.openshift.io", Version: "v1", Kind: "CredentialsRequest"}

	credRequestCloudProviderSpecKindMapping = map[string]string{
		"alibabacloud": "AlibabaCloudProviderSpec",
		"aws":          "AWSProviderSpec",
		"azure":        "AzureProviderSpec",
		"gcp":          "GCPProviderSpec",
		"ibmcloud":     "IBMCloudProviderSpec",
		"nutanix":      "NutanixProviderSpec",
		"openstack":    "OpenStackProviderSpec",
		"ovirt":        "OvirtProviderSpec",
		"powervs":      "IBMCloudPowerVSProviderSpec",
		"vsphere":      "VSphereProviderSpec",
	}
)

// NewExtractOptions is also used internally as part of image mirroring. For image mirroring
// internal use, extractManifests is set to true so image manifest files are searched for
// signature information to be returned for use by mirroring.
func NewExtractOptions(streams genericiooptions.IOStreams, extractManifests bool) *ExtractOptions {
	return &ExtractOptions{
		IOStreams:        streams,
		Directory:        ".",
		ExtractManifests: extractManifests,
	}
}

func NewExtract(f kcmdutil.Factory, streams genericiooptions.IOStreams) *cobra.Command {
	o := NewExtractOptions(streams, false)
	cmd := &cobra.Command{
		Use:   "extract",
		Short: "Extract the contents of an update payload to disk",
		Long: templates.LongDesc(`
			Extract the contents of a release image to disk.

			Extracts the contents of an OpenShift release image to disk for inspection or
			debugging. Update images contain manifests and metadata about the operators that
			must be installed on the cluster for a given version.

			The --tools and --command flags allow you to extract the appropriate client binaries
			for your operating system to disk. --tools will create archive files containing the
			current OS tools (or, if --command-os is set to '*', all OS versions). Specifying
			--command for either 'oc' or 'openshift-install' will extract the binaries directly.
			You may pass a PGP private key file with --signing-key which will create an ASCII
			armored sha256sum.txt.asc file describing the content that was extracted that is
			signed by the key. For more advanced signing, use the generated sha256sum.txt and an
			external tool like gpg.

			The --credentials-requests flag filters extracted manifests to only cloud credential
			requests. The --cloud flag further filters credential requests to a specific cloud.
			Valid values for --cloud include alibabacloud, aws, azure, gcp, ibmcloud, nutanix, openstack, ovirt, powervs, and vsphere.

			The --included flag filters extracted manifests to those that are expected to be included
			with the cluster.  Filters are cumulative, so '--credentials-requests --included' will
			only include cloud credential requests which are expected to be included with the cluster.
			If --install-config is set, it will be used to determine the expected cluster configuration,
			otherwise the command will interrogate your current cluster to determine its configuration.
			This command is most accurate when the version of the extracting client matches the version
			of the cluster under consideration.

			Instead of extracting the manifests, you can specify --git=DIR to perform a Git
			checkout of the source code that comprises the release. A warning will be printed
			if the component is not associated with source code. The command will not perform
			any destructive actions on your behalf except for executing a 'git checkout' which
			may change the current branch. Requires 'git' to be on your path.

			If the specified image supports multiple operating systems, the image that matches the
			current operating system will be chosen. Otherwise you must pass --filter-by-os to
			select the desired image.
		`),
		Example: templates.Examples(`
			# Use git to check out the source code for the current cluster release to DIR
			oc adm release extract --git=DIR

			# Extract cloud credential requests for AWS
			oc adm release extract --credentials-requests --cloud=aws

			# Use git to check out the source code for the current cluster release to DIR from linux/s390x image
			# Note: Wildcard filter is not supported; pass a single os/arch to extract
			oc adm release extract --git=DIR quay.io/openshift-release-dev/ocp-release:4.11.2 --filter-by-os=linux/s390x
		`),
		Run: func(cmd *cobra.Command, args []string) {
			kcmdutil.CheckErr(o.Complete(f, cmd, args))
			kcmdutil.CheckErr(o.Validate())
			kcmdutil.CheckErr(o.Run(cmd.Context()))
		},
	}
	flags := cmd.Flags()
	o.SecurityOptions.Bind(flags)
	o.FilterOptions.Bind(flags)
	o.ParallelOptions.Bind(flags)

	flags.StringVar(&o.ICSPFile, "icsp-file", o.ICSPFile, "Path to an ImageContentSourcePolicy file. If set, data from this file will be used to find alternative locations for images.")
	flags.MarkDeprecated("icsp-file", "support for it will be removed in a future release. Use --idms-file instead.")
	flags.StringVar(&o.IDMSFile, "idms-file", o.IDMSFile, "Path to an ImageDigestMirrorSet file. If set, data from this file will be used to find alternative locations for images. Mirrors will be tried first.")

	flags.StringVar(&o.From, "from", o.From, "Image containing the release payload.")
	flags.StringVar(&o.File, "file", o.File, "Extract a single file from the payload to standard output.")
	flags.StringVar(&o.Directory, "to", o.Directory, "Directory to write release contents to, defaults to the current directory.")

	flags.StringVar(&o.GitExtractDir, "git", o.GitExtractDir, "Check out the sources that created this release into the provided dir. Repos will be created at <dir>/<host>/<path>. Requires 'git' on your path.")
	flags.BoolVar(&o.Tools, "tools", o.Tools, "Extract the tools archives from the release image. Implies --command=*")
	flags.StringVar(&o.SigningKey, "signing-key", o.SigningKey, "Sign the sha256sum.txt generated by --tools with this GPG key. A sha256sum.txt.asc file signed by this key will be created. The key is assumed to be encrypted.")

	flags.StringVar(&o.Command, "command", o.Command, "Specify 'oc' or 'openshift-install' to extract the client for your operating system.")
	flags.StringVar(&o.CommandOperatingSystem, "command-os", o.CommandOperatingSystem, "Override which operating system command is extracted (mac, windows, linux) or can be specified with arch(linux/arm64, mac/amd64). You map specify '*' to extract all tool archives.")
	flags.StringVar(&o.FileDir, "dir", o.FileDir, "The directory on disk that file:// images will be copied under.")

	flags.BoolVar(&o.Included, "included", o.Included, "Exclude manifests that are not expected to be included in the cluster.")
	flags.StringVar(&o.InstallConfig, "install-config", o.InstallConfig, "Path to an install-config file, as consumed by the openshift-install command.  Works only in combination with --included.")

	flags.BoolVar(&o.CredentialsRequests, "credentials-requests", o.CredentialsRequests, "Exclude manifests which are not credential requests.")
	flags.StringVar(&o.Cloud, "cloud", o.Cloud, "Exclude credential requests which are not relevant to the given cloud provider.  Works only in combination with --credentials-requests.")

	flags.StringVarP(&o.Output, "output", "o", o.Output, "Output format. Supports 'commit' when used with '--git'.")
	return cmd
}

type ExtractOptions struct {
	genericiooptions.IOStreams

	SecurityOptions imagemanifest.SecurityOptions
	FilterOptions   imagemanifest.FilterOptions
	ParallelOptions imagemanifest.ParallelOptions

	// RESTConfig is a REST client configuration for connecting to a cluster if neccessary.
	RESTConfig *rest.Config

	ICSPFile string
	IDMSFile string

	Output string

	FromDir string
	From    string

	Tools                  bool
	Command                string
	CommandOperatingSystem string
	SigningKey             string

	// Included, if true, results in only included manifests getting extracted.
	// For example, manifests associated with optional capabilities will be excluded unless
	// the cluster configuration enables that capability.
	Included bool

	// InstallConfig is the path to an install-config file, as
	// consumed by the openshift-install command.
	InstallConfig string

	// CredentialsRequests, if true, results in only credential request manifests getting extracted.
	// If Cloud is specified, then only the credential requests for that cloud are extracted.
	CredentialsRequests bool
	Cloud               string

	// GitExtractDir is the path of a root directory to extract the source of a release to.
	GitExtractDir string

	Directory string
	File      string
	FileDir   string

	ExtractManifests bool
	Manifests        []manifest.Manifest

	// ImageReferences will be populated by Run if ExtractManifests is true and an image-references file is found.
	ImageReferences *imagev1.ImageStream

	ImageMetadataCallback extract.ImageMetadataFunc

	// files holds extracted files
	files []extractedFile
}

// extractedFile represents a file extracted from the release image
type extractedFile struct {
	name      string
	manifests []manifest.Manifest
	rawData   []byte // for non-manifest files like image-references, release-metadata
}

func (o *ExtractOptions) Complete(f kcmdutil.Factory, cmd *cobra.Command, args []string) error {
	switch {
	case len(args) == 1 && len(o.From) > 0, len(args) > 1:
		return fmt.Errorf("you may only specify a single image via --from or argument")
	}
	if len(o.From) > 0 {
		args = []string{o.From}
	}
	args, err := findArgumentsFromCluster(f, args)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return fmt.Errorf("you may only specify a single image via --from or argument")
	}
	o.From = args[0]
	if o.Included && o.InstallConfig == "" {
		if o.RESTConfig, err = f.ToRESTConfig(); err != nil {
			return err
		}
	}

	return o.FilterOptions.Complete(cmd.Flags())
}

func (o *ExtractOptions) Validate() error {
	return o.FilterOptions.Validate()
}

func (o *ExtractOptions) Run(ctx context.Context) error {
	sources := 0
	if o.Tools {
		sources++
	}
	if o.CredentialsRequests {
		sources++
	}
	if len(o.File) > 0 {
		sources++
	}
	if len(o.Command) > 0 {
		sources++
	}
	if len(o.GitExtractDir) > 0 {
		sources++
	}

	if len(o.Output) > 0 && len(o.GitExtractDir) == 0 {
		return fmt.Errorf("--output is only supported with --git")
	}

	if len(o.InstallConfig) > 0 && !o.Included {
		return fmt.Errorf("--install-config is only supported with --included")
	}

	if len(o.ICSPFile) > 0 && len(o.IDMSFile) > 0 {
		return fmt.Errorf("icsp-file and idms-file are mutually exclusive")
	}

	if len(o.Cloud) > 0 && !o.CredentialsRequests && !o.Included {
		return fmt.Errorf("--cloud is only supported with --credentials-requests or --included")
	}
	if len(o.Cloud) > 0 {
		if _, ok := credRequestCloudProviderSpecKindMapping[o.Cloud]; !ok {
			return fmt.Errorf("--cloud value not recognized, must be one of: %v", validCloudValues())
		}
	}

	if o.CredentialsRequests && !o.Included {
		fmt.Fprintln(o.ErrOut, "warning: if you intend to pass CredentialsRequests to ccoctl, you should use --included to filter out requests that your cluster is not expected to need.")
	}

	switch {
	case sources > 1:
		return fmt.Errorf("only one of --tools, --command, --credentials-requests, --file, or --git may be specified")
	case len(o.From) == 0:
		return fmt.Errorf("must specify an image containing a release payload with --from")
	case o.Directory != "" && o.Directory != "." && len(o.File) > 0:
		return fmt.Errorf("only one of --to and --file may be set")

	case len(o.GitExtractDir) > 0:
		return o.extractGit(o.GitExtractDir)
	case o.Tools:
		return o.extractTools()
	case len(o.Command) > 0:
		return o.extractCommand(o.Command)
	}

	if o.File == "" && o.Directory != "" {
		o.ExtractManifests = true
	}

	if o.Directory != "" {
		if err := os.MkdirAll(o.Directory, 0777); err != nil {
			return err
		}
	}

	src := o.From
	ref, err := imagesource.ParseReference(src)
	if err != nil {
		return err
	}
	opts := o.newPayloadExtractOptions(ref)

	imageMetadataCallbacks := []extract.ImageMetadataFunc{}
	if o.ImageMetadataCallback != nil {
		imageMetadataCallbacks = append(imageMetadataCallbacks, o.ImageMetadataCallback)
	}

	var metadataVerifyMsg string

	// releaseVersion records the version of the release being extracted, as recorded in the
	// release image. It is only consumed by log messages, so failing to determine it is
	// not fatal.
	var releaseVersion releaseVersionRecorder

	verifier := imagemanifest.NewVerifier()
	imageMetadataCallbacks = append(imageMetadataCallbacks, func(m *extract.Mapping, dgst, contentDigest digest.Digest, config *dockerv1client.DockerImageConfig, manifestListDigest digest.Digest) {
		verifier.Verify(dgst, contentDigest)
		// opts.Mappings has a single element, the release image, so this callback is
		// expected to run exactly once: keep the first version recorded. Should that ever
		// stop holding, the recorder says so instead of silently reporting whichever
		// image happened to be handled last.
		if version := releaseVersionFromImageConfig(config); version != "" {
			releaseVersion.Record(version)
		}
		if len(ref.Ref.ID) > 0 {
			metadataVerifyMsg = fmt.Sprintf("Extracted release payload created at %s", config.Created.Format(time.RFC3339))
		} else {
			metadataVerifyMsg = fmt.Sprintf("Extracted release payload from digest %s created at %s", dgst, config.Created.Format(time.RFC3339))
		}
	})

	opts.ImageMetadataCallback = func(m *extract.Mapping, dgst, contentDigest digest.Digest, config *dockerv1client.DockerImageConfig, manifestListDigest digest.Digest) {
		for _, callback := range imageMetadataCallbacks {
			callback(m, dgst, contentDigest, config, manifestListDigest)
		}
	}

	collector := &payloadFileCollector{}
	// o.ExtractManifests implies o.File == ""
	if o.ExtractManifests {
		opts.TarEntryCallback = collector.TarEntryCallback
	}

	fileFound := false
	if o.File != "" {
		opts.TarEntryCallback = func(hdr *tar.Header, _ extract.LayerInfo, r io.Reader) (bool, error) {
			if hdr.Name != o.File {
				return true, nil
			}
			fileFound = true
			_, err := io.Copy(o.Out, r)
			return false, err
		}
	}

	if err := opts.Run(); err != nil {
		return err
	}

	o.files = collector.files
	o.ImageReferences = collector.imageReferences

	if metadataVerifyMsg != "" {
		if o.File == "" && o.Out != nil {
			fmt.Fprintf(o.Out, "%s\n", metadataVerifyMsg)
		} else {
			klog.V(4).Info(metadataVerifyMsg)
		}
	}

	if !verifier.Verified() {
		err := fmt.Errorf("the release image failed content verification and may have been tampered with")
		if !o.SecurityOptions.SkipVerification {
			return err
		}
		fmt.Fprintf(o.ErrOut, "warning: %v\n", err)
	}

	if o.File != "" && !fileFound {
		return fmt.Errorf("image did not contain %s", o.File)
	}

	// Only output manifest errors if manifests were being extracted.
	// Do not return an error so current operation, e.g. mirroring, continues.
	if o.ExtractManifests && len(collector.errs) > 0 {
		fmt.Fprintf(o.ErrOut, "Errors: %s\n", errorList(collector.errs))
	}

	expectedProviderSpecKind := credRequestCloudProviderSpecKindMapping[o.Cloud]

	include := func(m *manifest.Manifest) error { return nil } // default to including everything
	if o.Included {
		// opts.Run has returned, so no metadata callback is still in flight; take the
		// lock anyway to keep the read ordered against the callback writes.
		extractedReleaseVersion := releaseVersion.Load()

		context := "connected cluster"
		inclusionConfig := manifest.InclusionConfiguration{}
		var platform string
		if o.InstallConfig == "" {
			inclusionConfig, platform, err = findClusterIncludeConfig(ctx, o.RESTConfig, extractedReleaseVersion, o.files, o)
		} else {
			inclusionConfig, platform, err = findClusterIncludeConfigFromInstallConfig(o.InstallConfig, o.files, extractedReleaseVersion)
			context = o.InstallConfig
		}
		if err != nil {
			return err
		}
		if platform != "" {
			if o.Cloud != "" && platform != o.Cloud {
				return fmt.Errorf("--cloud %q set, but %s has %q", o.Cloud, context, platform)
			}
			var ok bool
			if expectedProviderSpecKind, ok = credRequestCloudProviderSpecKindMapping[platform]; !ok {
				return fmt.Errorf("unrecognized platform for CredentialsRequests: %q", platform)
			}
		}
		include = newIncluder(inclusionConfig)
	}

	for _, f := range o.files {
		var out io.Writer = o.Out
		if len(f.rawData) > 0 {
			if out != nil && !o.CredentialsRequests {
				// Write raw data (image-references, release-metadata)
				err := func() error {
					if o.Directory != "" {
						file, err := os.Create(filepath.Join(o.Directory, f.name))
						if err != nil {
							return fmt.Errorf("error creating file %s: %w", f.name, err)
						}
						defer file.Close()
						out = file
					}
					if out == nil {
						return nil
					}
					if _, err := out.Write(f.rawData); err != nil {
						return fmt.Errorf("error writing file %s: %w", f.name, err)
					}
					return nil
				}()
				if err != nil {
					return err
				}
			}
		} else {
			for i := len(f.manifests) - 1; i >= 0; i-- {
				if o.Included && o.CredentialsRequests && f.manifests[i].GVK == credentialsRequestGVK && len(f.manifests[i].Obj.GetAnnotations()) == 0 {
					klog.V(4).Infof("Including %s for manual CredentialsRequests, despite lack of annotations", f.manifests[i].String())
				} else if err := include(&f.manifests[i]); err != nil {
					klog.V(4).Infof("Excluding %s: %s", f.manifests[i].String(), err)
					f.manifests = append(f.manifests[:i], f.manifests[i+1:]...)
				}
			}

			o.Manifests = append(o.Manifests, f.manifests...)
			manifests := make([]manifest.Manifest, 0, len(f.manifests))
			for _, m := range f.manifests {
				if o.CredentialsRequests {
					if m.GVK != credentialsRequestGVK {
						continue
					}
					if expectedProviderSpecKind != "" {
						kind, _, err := unstructured.NestedString(m.Obj.Object, "spec", "providerSpec", "kind")
						if err != nil {
							return fmt.Errorf("error extracting cred request kind: %w", err)
						}
						if kind != expectedProviderSpecKind {
							continue
						}
					}
				}
				manifests = append(manifests, m)
			}

			if len(manifests) == 0 {
				continue
			}

			err := func() error {
				// Write manifests as YAML
				if o.Directory != "" {
					file, err := os.Create(filepath.Join(o.Directory, f.name))
					if err != nil {
						return fmt.Errorf("error creating file %s: %w", f.name, err)
					}
					defer file.Close()
					out = file
				}
				if out == nil {
					return nil
				}
				for _, m := range manifests {
					yamlBytes, err := yaml.JSONToYAML(m.Raw)
					if err != nil {
						return fmt.Errorf("error serializing manifest in %s: %w", f.name, err)
					}
					fmt.Fprintf(out, "---\n")
					if _, err := out.Write(yamlBytes); err != nil {
						return fmt.Errorf("error writing manifest in %s: %w", f.name, err)
					}
				}
				return nil
			}()
			if err != nil {
				return err
			}
		}
	}

	return nil

}

func (o *ExtractOptions) extractGit(dir string) error {
	switch o.Output {
	case "commit", "":
	default:
		return fmt.Errorf("the only supported option for --output is 'commit'")
	}

	if err := os.MkdirAll(dir, 0777); err != nil {
		return err
	}

	opts := NewInfoOptions(o.IOStreams)
	opts.SecurityOptions = o.SecurityOptions
	opts.FilterOptions = o.FilterOptions
	opts.FileDir = o.FileDir
	release, err := opts.LoadReleaseInfo(o.From, false)
	if err != nil {
		return err
	}

	hadErrors := false
	var once sync.Once
	alreadyExtracted := make(map[string]string)
	ctx, cancelFn := context.WithCancel(context.Background())
	defer cancelFn()
	q := workqueue.New(8, ctx.Done())
	q.Batch(func(w workqueue.Work) {
		for _, ref := range release.References.Spec.Tags {
			repo := ref.Annotations[annotationBuildSourceLocation]
			commit := ref.Annotations[annotationBuildSourceCommit]
			if len(repo) == 0 || len(commit) == 0 {
				if klog.V(2).Enabled() {
					klog.Infof("Tag %s has no source info", ref.Name)
				} else {
					fmt.Fprintf(o.ErrOut, "warning: Tag %s has no source info\n", ref.Name)
				}
				continue
			}
			if oldCommit, ok := alreadyExtracted[repo]; ok {
				if oldCommit != commit {
					fmt.Fprintf(o.ErrOut, "warning: Repo %s referenced more than once with different commits, only checking out the first reference\n", repo)
				}
				continue
			}
			alreadyExtracted[repo] = commit

			w.Parallel(func() {
				buf := &bytes.Buffer{}
				extractedRepo, err := ensureCloneForRepo(dir, repo, nil, buf, buf)
				if err != nil {
					once.Do(func() { hadErrors = true })
					fmt.Fprintf(o.ErrOut, "error: cloning %s: %v\n%s\n", repo, err, buf.String())
					return
				}

				switch o.Output {
				case "commit":
					klog.V(2).Infof("Checkout %s from %s ...", commit, repo)
					buf.Reset()
					ok, err := extractedRepo.VerifyCommit(repo, commit)
					if err != nil {
						once.Do(func() { hadErrors = true })
						fmt.Fprintf(o.ErrOut, "error: could not find commit %s in %s: %v\n%s\n", commit, repo, err, buf.String())
						return
					}
					if !ok {
						once.Do(func() { hadErrors = true })
						fmt.Fprintf(o.ErrOut, "error: could not find commit %s in %s", commit, repo)
						return
					}
					fmt.Fprintf(o.Out, "%s %s\n", extractedRepo.path, commit)

				case "":
					klog.V(2).Infof("Checkout %s from %s ...", commit, repo)
					buf.Reset()
					if err := extractedRepo.CheckoutCommit(repo, commit, buf, buf); err != nil {
						once.Do(func() { hadErrors = true })
						fmt.Fprintf(o.ErrOut, "error: checking out commit for %s: %v\n%s\n", repo, err, buf.String())
						return
					}
					fmt.Fprintf(o.Out, "%s\n", extractedRepo.path)
				}
			})
		}
	})
	if hadErrors {
		return kcmdutil.ErrExit
	}
	return nil
}

// payloadFileCollector buffers the contents of a release payload as the payload image's
// layers are walked, so that the files can be processed once the whole payload is known.
type payloadFileCollector struct {
	// files holds the collected files, in the order they were read.
	files []extractedFile

	// imageReferences holds the parsed image-references file, if the payload had one.
	imageReferences *imagev1.ImageStream

	// errs holds one error per manifest that could not be parsed. Collection continues
	// after a parse failure, so that one unreadable manifest does not hide the rest of
	// the payload.
	errs []error
}

// TarEntryCallback collects one entry of a release payload. It is an extract.TarEntryFunc,
// and the payload is complete once the extraction it was passed to has finished.
func (c *payloadFileCollector) TarEntryCallback(hdr *tar.Header, _ extract.LayerInfo, r io.Reader) (bool, error) {
	if hdr.Name == "image-references" {
		buf := &bytes.Buffer{}
		if _, err := io.Copy(buf, r); err != nil {
			return false, fmt.Errorf("unable to load image-references from release payload: %w", err)
		}

		c.imageReferences = &imagev1.ImageStream{}
		if err := json.Unmarshal(buf.Bytes(), c.imageReferences); err != nil {
			return false, fmt.Errorf("unable to load image-references from release payload: %w", err)
		}
		if c.imageReferences.APIVersion != "image.openshift.io/v1" {
			return false, fmt.Errorf("unrecognized image-references in release payload: API version %q is not image.openshift.io/v1", c.imageReferences.APIVersion)
		} else if c.imageReferences.Kind != "ImageStream" {
			return false, fmt.Errorf("unrecognized image-references in release payload: kind %q is not ImageStream", c.imageReferences.Kind)
		}

		c.files = append(c.files, extractedFile{
			name:    hdr.Name,
			rawData: buf.Bytes(),
		})
		return true, nil
	} else if hdr.Name == "release-metadata" {
		buf := &bytes.Buffer{}
		if _, err := io.Copy(buf, r); err != nil {
			return false, err
		}
		c.files = append(c.files, extractedFile{
			name:    hdr.Name,
			rawData: buf.Bytes(),
		})
		return true, nil
	}

	if ext := path.Ext(hdr.Name); len(ext) == 0 || !(ext == ".yaml" || ext == ".yml" || ext == ".json") {
		return true, nil
	}
	klog.V(4).Infof("Found manifest %s", hdr.Name)
	ms, err := manifest.ParseManifests(r)
	if err != nil {
		c.errs = append(c.errs, fmt.Errorf("error parsing %s: %w", hdr.Name, err))
		return true, nil
	}

	if len(ms) == 0 {
		return true, nil
	}

	c.files = append(c.files, extractedFile{
		name:      hdr.Name,
		manifests: ms,
	})
	return true, nil
}

// newPayloadExtractOptions returns options that read the release-manifests directory out of
// the release image at ref, using the transport, mirroring and verification settings of the
// extraction in progress.
func (o *ExtractOptions) newPayloadExtractOptions(ref imagesource.TypedImageReference) *extract.ExtractOptions {
	opts := extract.NewExtractOptions(genericiooptions.IOStreams{Out: o.Out, ErrOut: o.ErrOut})
	opts.ParallelOptions = o.ParallelOptions
	opts.SecurityOptions = o.SecurityOptions
	opts.FilterOptions = o.FilterOptions
	opts.FileDir = o.FileDir
	opts.OnlyFiles = true
	opts.ICSPFile = o.ICSPFile
	opts.IDMSFile = o.IDMSFile
	opts.Mappings = []extract.Mapping{
		{
			ImageRef: ref,

			From: "release-manifests/",
		},
	}
	return opts
}

// ReleasePayloadFiles returns the files of the release payload held in image. It serves
// callers that have to inspect a release other than the one being extracted, such as the
// one a connected cluster is currently running, so it buffers the payload in memory and
// writes nothing to disk.
func (o *ExtractOptions) ReleasePayloadFiles(image string) ([]extractedFile, error) {
	ref, err := imagesource.ParseReference(image)
	if err != nil {
		return nil, err
	}

	opts := o.newPayloadExtractOptions(ref)
	collector := &payloadFileCollector{}
	opts.TarEntryCallback = collector.TarEntryCallback

	verifier := imagemanifest.NewVerifier()
	opts.ImageMetadataCallback = func(m *extract.Mapping, dgst, contentDigest digest.Digest, config *dockerv1client.DockerImageConfig, manifestListDigest digest.Digest) {
		verifier.Verify(dgst, contentDigest)
	}

	if err := opts.Run(); err != nil {
		return nil, err
	}

	if !verifier.Verified() {
		err := fmt.Errorf("the release image %s failed content verification and may have been tampered with", image)
		if !o.SecurityOptions.SkipVerification {
			return nil, err
		}
		fmt.Fprintf(o.ErrOut, "warning: %v\n", err)
	}

	// The caller only looks at which manifests a release contains, so a manifest that
	// cannot be parsed is reported and skipped rather than failing the extraction.
	if len(collector.errs) > 0 {
		fmt.Fprintf(o.ErrOut, "Errors reading %s: %s\n", image, errorList(collector.errs))
	}

	return collector.files, nil
}

// releaseVersionRecorder keeps the first release version recorded and ignores the rest.
// The metadata callbacks may be invoked in parallel, so access is synchronized (the
// verifier uses the same lock-based guard). The zero value is ready to use.
type releaseVersionRecorder struct {
	mu      sync.Mutex
	version string
}

// Record stores the first version passed and discards later, different versions with a
// warning. Recording the same version repeatedly is a no-op.
func (r *releaseVersionRecorder) Record(version string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.version == "" {
		r.version = version
		return
	}
	if r.version != version {
		klog.Warningf("Ignoring release version %q from an additional image; the release being extracted was already determined to be %q.", version, r.version)
	}
}

// Load returns the recorded version, or the empty string when none was recorded.
func (r *releaseVersionRecorder) Load() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.version
}

// releaseVersionFromImageConfig returns the version of the release recorded in the release
// image's configuration. When it cannot be determined, it logs why and returns the empty
// string rather than an error.
func releaseVersionFromImageConfig(config *dockerv1client.DockerImageConfig) string {
	switch {
	case config == nil:
		klog.V(2).Info("Cannot determine the version of the release being extracted: the image has no configuration.")
	case config.Config == nil:
		klog.V(2).Info("Cannot determine the version of the release being extracted: the image configuration has no container configuration.")
	default:
		version, ok := config.Config.Labels[annotationReleaseVersion]
		if !ok {
			klog.V(2).Infof("Cannot determine the version of the release being extracted: the image configuration has no %q label.", annotationReleaseVersion)
			break
		}
		klog.V(4).Infof("The version of the release being extracted is %q.", version)
		return version
	}
	return ""
}

func validCloudValues() []string {
	values := make([]string, 0, len(credRequestCloudProviderSpecKindMapping))
	for k := range credRequestCloudProviderSpecKindMapping {
		values = append(values, k)
	}
	return values
}
