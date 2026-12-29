package release

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"k8s.io/utils/ptr"

	"golang.org/x/crypto/openpgp"
	terminal "golang.org/x/term"

	"k8s.io/klog/v2"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	appsv1client "k8s.io/client-go/kubernetes/typed/apps/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"

	"github.com/MakeNowJust/heredoc"
	"github.com/blang/semver"
	configv1 "github.com/openshift/api/config/v1"
	configv1client "github.com/openshift/client-go/config/clientset/versioned/typed/config/v1"
	imagereference "github.com/openshift/library-go/pkg/image/reference"
	"github.com/openshift/library-go/pkg/manifest"
	"github.com/openshift/oc/pkg/cli/admin/internal/codesign"
	"github.com/openshift/oc/pkg/cli/image/extract"
	"github.com/openshift/oc/pkg/cli/image/imagesource"
	"github.com/openshift/oc/pkg/version"
)

// extractTarget describes how a file in the release image can be extracted to disk.
type extractTarget struct {
	OS       string
	Arch     string
	Command  string
	Optional bool
	NewArch  bool

	InjectReleaseImage        bool
	InjectReleaseVersion      bool
	InjectReleaseArchitecture bool
	SignMachOBinary           bool

	ArchiveFormat     string
	AsArchive         bool
	AsZip             bool
	Readme            string
	LinkTo            []string
	TargetCommandName string

	Mapping extract.Mapping
}

// installConfig is a stub for loading what we need from install-configs without having to vendor all of github.com/openshift/installer/pkg/types.
type installConfig struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`
	Platform          map[string]interface{}                   `json:"platform"`
	Capabilities      *configv1.ClusterVersionCapabilitiesSpec `json:"capabilities,omitempty"`
	FeatureSet        configv1.FeatureSet                      `json:"featureSet,omitempty"`
}

type includer func(m *manifest.Manifest) error

// extractTools extracts all referenced commands as archives in the target dir.
func (o *ExtractOptions) extractTools() error {
	return o.extractCommand("")
}

var (
	readmeInstallUnix = heredoc.Doc(`
	# OpenShift Install

	The OpenShift installer \u0060openshift-install\u0060 makes it easy to get a cluster
	running on the public cloud or your local infrastructure.

	To learn more about installing OpenShift, visit [docs.redhat.com](https://docs.redhat.com/en/documentation/openshift_container_platform/)
	and select the version of OpenShift you are using.

	## Installing the tools

	After extracting this archive, you can move the \u0060openshift-install\u0060 binary
	to a location on your PATH such as \u0060/usr/local/bin\u0060, or keep it in a temporary
	directory and reference it via \u0060./openshift-install\u0060.

	## License

	OpenShift is licensed under the Apache Public License 2.0. The source code for this
	program is [located on github](https://github.com/openshift/installer).
	`)

	readmeCLIUnix = heredoc.Doc(`
	# OpenShift Clients

	The OpenShift client \u0060oc\u0060 simplifies working with Kubernetes and OpenShift
	clusters, offering a number of advantages over \u0060kubectl\u0060 such as easy login,
	kube config file management, and access to developer tools. The \u0060kubectl\u0060
	binary is included alongside for when strict Kubernetes compliance is necessary.

	To learn more about OpenShift, visit [docs.redhat.com](https://docs.redhat.com/en/documentation/openshift_container_platform/)
	and select the version of OpenShift you are using.

	## Installing the tools

	After extracting this archive, move the \u0060oc\u0060 and \u0060kubectl\u0060 binaries
	to a location on your PATH such as \u0060/usr/local/bin\u0060. Then run:

	    oc login [API_URL]

	to start a session against an OpenShift cluster. After login, run \u0060oc\u0060 and
	\u0060oc help\u0060 to learn more about how to get started with OpenShift.

	## License

	OpenShift is licensed under the Apache Public License 2.0. The source code for this
	program is [located on github](https://github.com/openshift/oc).
	`)

	readmeCLIWindows = heredoc.Doc(`
	# OpenShift Clients

	The OpenShift client \u0060oc.exe\u0060 simplifies working with Kubernetes and OpenShift
	clusters, offering a number of advantages over \u0060kubectl.exe\u0060 such as easy login,
	kube config file management, and access to developer tools.

	To learn more about OpenShift, visit [docs.redhat.com](https://docs.redhat.com/en/documentation/openshift_container_platform/)
	and select the version of OpenShift you are using.

	## Installing the tools

	After extracting this archive, move the \u0060oc.exe\u0060 binary	to a location on your
	PATH. Then run:

	    oc login [API_URL]

	to start a session against an OpenShift cluster. After login, run \u0060oc.exe\u0060 and
	\u0060oc.exe help\u0060 to learn more about how to get started with OpenShift.

	If you would like to use \u0060kubectl.exe\u0060 instead, copy the \u0060oc.exe\u0060 file
	and rename it to \u0060kubectl.exe\u0060. The interface will follow the conventions of that
	CLI.

	## License

	OpenShift is licensed under the Apache Public License 2.0. The source code for this
	program is [located on github](https://github.com/openshift/oc).
	`)

	readmeCCOUnix = heredoc.Doc(`
	# Cloud Credential Operator utility

	The ccoctl tool provides various commands to assist with the creating and maintenance of
	cloud credentials from outside the cluster (necessary when CCO is put in "Manual" mode).

	To learn more about OpenShift, visit [docs.redhat.com](https://docs.redhat.com/en/documentation/openshift_container_platform/)
	and select the version of OpenShift you are using.

	## Installing the tools

	After extracting this archive, move the \u0060ccoctl\u0060 binary to a location on your
	PATH such as \u0060/usr/local/bin\u0060, or keep it in a temporary directory and
	reference it via \u0060./ccoctl\u0060.

	## License

	OpenShift is licensed under the Apache Public License 2.0. The source code for this
	program is [located on github](https://github.com/openshift/cloud-credential-operator).
	`)

	// indicates that the architecture of the binary matches the release payload
	targetReleaseArch = "release-arch"
)

// extractTools extracts specific commands out of images referenced by the release image.
// TODO: in the future the metadata this command contains might be loaded from the release
//
//	image, but we must maintain compatibility with older payloads if so
func (o *ExtractOptions) extractCommand(command string) error {
	// Available targets is treated as a GA API and may not be changed without backwards
	// compatibility of at least N-2 releases.
	availableTargets := []extractTarget{
		{
			OS:      "darwin",
			Arch:    "amd64",
			Command: "oc",
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/mac/oc"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-mac-%s.tar.gz",
		},
		{
			OS:      "darwin",
			Arch:    "arm64",
			Command: "oc",
			NewArch: true,
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/mac_arm64/oc"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			SignMachOBinary:      true,
			ArchiveFormat:        "openshift-client-mac-arm64-%s.tar.gz",
		},
		{
			OS:      "linux",
			Arch:    targetReleaseArch,
			Command: "oc",
			Mapping: extract.Mapping{Image: "cli", From: "usr/bin/oc"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-linux-%s.tar.gz",
		},
		{
			OS:      "linux",
			Arch:    "amd64",
			Command: "oc",
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/linux_amd64/oc"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-linux-amd64-%s.tar.gz",
		},
		{
			OS:      "linux",
			Arch:    "amd64",
			Command: "oc.rhel9",
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/linux_amd64/oc.rhel9"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-linux-amd64-rhel9-%s.tar.gz",
			TargetCommandName:    "oc",
		},
		{
			OS:      "linux",
			Arch:    "amd64",
			Command: "oc.rhel8",
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/linux_amd64/oc.rhel8"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-linux-amd64-rhel8-%s.tar.gz",
			TargetCommandName:    "oc",
		},
		{
			OS:      "linux",
			Arch:    "arm64",
			Command: "oc",
			NewArch: true,
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/linux_arm64/oc"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-linux-arm64-%s.tar.gz",
		},
		{
			OS:      "linux",
			Arch:    "arm64",
			Command: "oc.rhel9",
			NewArch: true,
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/linux_arm64/oc.rhel9"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-linux-arm64-rhel9-%s.tar.gz",
			TargetCommandName:    "oc",
		},
		{
			OS:      "linux",
			Arch:    "arm64",
			Command: "oc.rhel8",
			NewArch: true,
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/linux_arm64/oc.rhel8"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-linux-arm64-rhel8-%s.tar.gz",
			TargetCommandName:    "oc",
		},
		{
			OS:      "linux",
			Arch:    "ppc64le",
			Command: "oc",
			NewArch: true,
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/linux_ppc64le/oc"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-linux-ppc64le-%s.tar.gz",
		},
		{
			OS:      "linux",
			Arch:    "ppc64le",
			Command: "oc.rhel9",
			NewArch: true,
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/linux_ppc64le/oc.rhel9"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-linux-ppc64le-rhel9-%s.tar.gz",
			TargetCommandName:    "oc",
		},
		{
			OS:      "linux",
			Arch:    "ppc64le",
			Command: "oc.rhel8",
			NewArch: true,
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/linux_ppc64le/oc.rhel8"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-linux-ppc64le-rhel8-%s.tar.gz",
			TargetCommandName:    "oc",
		},
		{
			OS:      "linux",
			Arch:    "s390x",
			Command: "oc.rhel9",
			NewArch: true,
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/linux_s390x/oc.rhel9"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-linux-s390x-rhel9-%s.tar.gz",
			TargetCommandName:    "oc",
		},
		{
			OS:      "linux",
			Arch:    "s390x",
			Command: "oc.rhel8",
			NewArch: true,
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/linux_s390x/oc.rhel8"},

			LinkTo:               []string{"kubectl"},
			Readme:               readmeCLIUnix,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-linux-s390x-rhel8-%s.tar.gz",
			TargetCommandName:    "oc",
		},
		{
			OS:      "windows",
			Arch:    "amd64",
			Command: "oc",
			Mapping: extract.Mapping{Image: "cli-artifacts", From: "usr/share/openshift/windows/oc.exe"},

			Readme:               readmeCLIWindows,
			InjectReleaseVersion: true,
			ArchiveFormat:        "openshift-client-windows-%s.zip",
			AsZip:                true,
		},
		{
			OS:      "darwin",
			Arch:    "amd64",
			Command: "openshift-install",
			Mapping: extract.Mapping{Image: "installer-artifacts", From: "usr/share/openshift/mac/openshift-install"},

			Readme:                    readmeInstallUnix,
			InjectReleaseImage:        true,
			InjectReleaseVersion:      true,
			InjectReleaseArchitecture: true,
			ArchiveFormat:             "openshift-install-mac-%s.tar.gz",
		},
		{
			OS:      "darwin",
			Arch:    "arm64",
			Command: "openshift-install",
			NewArch: true,
			Mapping: extract.Mapping{Image: "installer-artifacts", From: "usr/share/openshift/mac_arm64/openshift-install"},

			Readme:                    readmeInstallUnix,
			InjectReleaseImage:        true,
			InjectReleaseVersion:      true,
			InjectReleaseArchitecture: true,
			SignMachOBinary:           true,
			ArchiveFormat:             "openshift-install-mac-arm64-%s.tar.gz",
		},
		{
			OS:      "linux",
			Arch:    targetReleaseArch,
			Command: "openshift-install",
			Mapping: extract.Mapping{Image: "installer", From: "usr/bin/openshift-install"},

			Readme:                    readmeInstallUnix,
			InjectReleaseImage:        true,
			InjectReleaseVersion:      true,
			InjectReleaseArchitecture: true,
			ArchiveFormat:             "openshift-install-linux-%s.tar.gz",
		},
		{
			OS:      "linux",
			Arch:    "amd64",
			Command: "openshift-install",
			NewArch: true,
			Mapping: extract.Mapping{Image: "installer-artifacts", From: "usr/share/openshift/linux_amd64/openshift-install"},

			Readme:                    readmeInstallUnix,
			InjectReleaseImage:        true,
			InjectReleaseVersion:      true,
			InjectReleaseArchitecture: true,
			ArchiveFormat:             "openshift-install-linux-amd64-%s.tar.gz",
		},
		{
			OS:      "linux",
			Arch:    "arm64",
			Command: "openshift-install",
			NewArch: true,
			Mapping: extract.Mapping{Image: "installer-artifacts", From: "usr/share/openshift/linux_arm64/openshift-install"},

			Readme:                    readmeInstallUnix,
			InjectReleaseImage:        true,
			InjectReleaseVersion:      true,
			InjectReleaseArchitecture: true,
			ArchiveFormat:             "openshift-install-linux-arm64-%s.tar.gz",
		},
		{
			OS:       "linux",
			Arch:     targetReleaseArch,
			Command:  "openshift-baremetal-install",
			Optional: true,
			Mapping:  extract.Mapping{Image: "baremetal-installer", From: "usr/bin/openshift-install"},

			Readme:                    readmeInstallUnix,
			InjectReleaseImage:        true,
			InjectReleaseVersion:      true,
			InjectReleaseArchitecture: true,
			ArchiveFormat:             "openshift-baremetal-install-linux-%s.tar.gz",
		},
		{
			OS:       "linux",
			Arch:     targetReleaseArch,
			Command:  "openshift-install-fips",
			Optional: true,
			Mapping:  extract.Mapping{Image: "baremetal-installer", From: "usr/bin/openshift-install"},

			Readme:                    readmeInstallUnix,
			InjectReleaseImage:        true,
			InjectReleaseVersion:      true,
			InjectReleaseArchitecture: true,
			ArchiveFormat:             "openshift-install-rhel-%s.tar.gz",
		},
		{
			OS:      "linux",
			Arch:    targetReleaseArch,
			Command: "ccoctl",
			NewArch: true,
			Mapping: extract.Mapping{Image: "cloud-credential-operator", From: "usr/bin/ccoctl"},

			Readme:        readmeCCOUnix,
			ArchiveFormat: "ccoctl-linux-%s.tar.gz",
		},
		{
			OS:      "linux",
			Arch:    targetReleaseArch,
			Command: "ccoctl.rhel8",
			NewArch: true,
			Mapping: extract.Mapping{Image: "cloud-credential-operator", From: "usr/bin/ccoctl.rhel8"},

			Readme:            readmeCCOUnix,
			ArchiveFormat:     "ccoctl-linux-rhel8-%s.tar.gz",
			TargetCommandName: "ccoctl",
		},
		{
			OS:      "linux",
			Arch:    targetReleaseArch,
			Command: "ccoctl.rhel9",
			NewArch: true,
			Mapping: extract.Mapping{Image: "cloud-credential-operator", From: "usr/bin/ccoctl.rhel9"},

			Readme:            readmeCCOUnix,
			ArchiveFormat:     "ccoctl-linux-rhel9-%s.tar.gz",
			TargetCommandName: "ccoctl",
		},
	}

	currentArch := runtime.GOARCH
	currentOS := runtime.GOOS
	if len(o.CommandOperatingSystem) > 0 {
		currentOS = o.CommandOperatingSystem
		if currentOS == "*" {
			currentArch = "*"
		} else {
			parsed := strings.Split(currentOS, "/")
			switch len(parsed) {
			case 1:
				// --command-os=linux
				currentArch = "amd64"
			case 2:
				// --command-os=linux/amd64
				currentOS = parsed[0]
				currentArch = parsed[1]
			default:
				return fmt.Errorf("invalid --command-os value")
			}

		}
	}
	if currentOS == "mac" {
		currentOS = "darwin"
	}

	// Select the subset of targets based on command line input
	var willArchive bool
	var targets []extractTarget

	// Filter by command, or gather all non-optional targets
	if len(command) > 0 {
		for _, target := range availableTargets {
			if target.Command == command {
				targets = append(targets, target)
			}
		}
	} else {
		for _, target := range availableTargets {
			if !target.Optional {
				targets = append(targets, target)
			}
		}
	}

	// If the user didn't specify a command, or the operating system is set
	// to '*', we'll produce an archive
	if len(command) == 0 || o.CommandOperatingSystem == "*" {
		for i := range targets {
			targets[i].AsArchive = true
			targets[i].AsZip = targets[i].OS == "windows"
		}
	}

	if len(targets) == 0 {
		switch {
		case len(command) > 0 && currentOS != "*":
			return fmt.Errorf("command %q does not exist in targets or does not support the operating system %q", o.Command, currentOS)
		case len(command) > 0:
			return fmt.Errorf("the supported commands are 'oc', 'openshift-install', `openshift-baremetal-install` and 'ccoctl'")
		default:
			return fmt.Errorf("no available commands")
		}
	}

	var hashFn = sha256.New
	var signer *openpgp.Entity
	if willArchive && len(o.SigningKey) > 0 {
		key, err := os.ReadFile(o.SigningKey)
		if err != nil {
			return err
		}
		keyring, err := openpgp.ReadArmoredKeyRing(bytes.NewBuffer(key))
		if err != nil {
			return err
		}
		for _, key := range keyring {
			if !key.PrivateKey.CanSign() {
				continue
			}
			fmt.Fprintf(o.Out, "Enter password for private key: ")
			password, err := terminal.ReadPassword(int(syscall.Stdin))
			fmt.Fprintln(o.Out)
			if err != nil {
				return err
			}
			if err := key.PrivateKey.Decrypt(password); err != nil {
				return fmt.Errorf("unable to decrypt signing key: %v", err)
			}
			for i, subkey := range key.Subkeys {
				if err := subkey.PrivateKey.Decrypt(password); err != nil {
					return fmt.Errorf("unable to decrypt signing subkey %d: %v", i, err)
				}
			}
			signer = key
			break
		}
		if signer == nil {
			return fmt.Errorf("no private key exists in %s capable of signing the output", o.SigningKey)
		}
	}

	// load the release image
	dir := o.Directory
	infoOptions := NewInfoOptions(o.IOStreams)
	infoOptions.SecurityOptions = o.SecurityOptions
	infoOptions.FilterOptions = o.FilterOptions
	infoOptions.FileDir = o.FileDir
	infoOptions.ICSPFile = o.ICSPFile
	infoOptions.IDMSFile = o.IDMSFile
	release, err := infoOptions.LoadReleaseInfo(o.From, false)
	if err != nil {
		return err
	}
	releaseArch := release.Config.Architecture
	releaseName := release.PreferredName()
	refExact := release.ImageRef
	releaseArchitecture := release.Platform()
	refExact.Ref.Tag = ""
	// if the release image is manifestlist image, we'll not change digest with
	// arch based sha. Because we want that the extracted tool can be used for all archs.
	if len(release.ManifestListDigest) == 0 {
		refExact.Ref.ID = release.Digest.String()
	} else {
		// if the image is manifestlisted, use the manifestlist digest.
		refExact.Ref.ID = release.ManifestListDigest.String()
	}
	exactReleaseImage := refExact.String()

	targetArchCommands := make(map[string]struct{})
	// resolve target image references to their pull specs
	missing := sets.NewString()
	var validTargets []extractTarget
	for _, target := range targets {
		if currentOS != "*" && target.OS != currentOS {
			klog.V(2).Infof("Skipping %s, does not match current OS %s", target.ArchiveFormat, target.OS)
			continue
		}
		if currentArch != "*" && target.Arch != currentArch {
			if currentArch != releaseArch || target.Arch != targetReleaseArch {
				klog.V(2).Infof("Skipping %s, does not match current architecture %s", target.ArchiveFormat, target.Arch)
				continue
			}
		}

		if target.Arch == targetReleaseArch {
			targetArchCommands[target.Command] = struct{}{}
		}

		if target.OS == "linux" && target.Arch == releaseArch {
			if _, ok := targetArchCommands[target.Command]; ok {
				// Some target commands have release-arch types that defines extracting
				// the command in whatever release architecture type is set(e.g. linux/amd64)
				// But there is also another target type for these commands specifically set to
				// each architecture type(linux/amd64, linux/arm64) and it is expected that
				// one of these arch types collide with release-arch type. Thus,
				// to prevent duplicate extraction, we have to skip the one colliding with release-arch type.
				// However, we need to skip per command name because some command may not have release-arch type.
				klog.V(2).Infof("Skipping duplicate %s", target.ArchiveFormat)
				continue
			}
		}
		spec, err := findImageSpec(release.References, target.Mapping.Image, o.From)
		if err != nil && !target.NewArch {
			missing.Insert(target.Mapping.Image)
			continue
		}
		klog.V(2).Infof("Will extract %s from %s", target.Mapping.From, spec)
		ref, err := imagereference.Parse(spec)
		if err != nil {
			return err
		}
		target.Mapping.Image = spec
		target.Mapping.ImageRef = imagesource.TypedImageReference{Ref: ref, Type: imagesource.DestinationRegistry}
		// if the name of the extracted binary is set to different from the
		// actual command name, we set it to new target command name.
		if target.TargetCommandName != "" {
			target.Command = target.TargetCommandName
		}
		if target.AsArchive {
			willArchive = true
			target.Mapping.Name = fmt.Sprintf(target.ArchiveFormat, releaseName)
			target.Mapping.To = filepath.Join(dir, target.Mapping.Name)
		} else {
			target.Mapping.To = filepath.Join(dir, target.Command)
			target.Mapping.Name = fmt.Sprintf("%s-%s-%s", target.OS, target.Arch, target.Command)
		}
		validTargets = append(validTargets, target)
	}

	if len(validTargets) == 0 {
		if len(missing) == 1 {
			return fmt.Errorf("the image %q containing the desired command is not available", missing.List()[0])
		}
		if len(missing) > 1 {
			return fmt.Errorf("some required images are missing: %s", strings.Join(missing.List(), ", "))
		}
		return fmt.Errorf("the command '%s' is not available for %s/%s on %s", command, currentOS, currentArch, o.From)
	}
	if len(missing) > 0 {
		fmt.Fprintf(o.ErrOut, "warning: Some commands can not be extracted due to missing images: %s\n", strings.Join(missing.List(), ", "))
	}

	// will extract in parallel
	opts := extract.NewExtractOptions(genericiooptions.IOStreams{Out: o.Out, ErrOut: o.ErrOut})
	opts.ParallelOptions = o.ParallelOptions
	opts.SecurityOptions = o.SecurityOptions
	opts.FilterOptions = o.FilterOptions
	opts.ICSPFile = o.ICSPFile
	opts.IDMSFile = o.IDMSFile
	opts.OnlyFiles = true

	// create the mapping lookup of the valid targets
	var extractLock sync.Mutex
	targetsByName := make(map[string]extractTarget)
	for _, target := range validTargets {
		targetsByName[target.Mapping.Name] = target
		opts.Mappings = append(opts.Mappings, target.Mapping)
	}
	hashByTargetName := make(map[string]string)

	// ensure to is a directory
	if err := os.MkdirAll(dir, 0777); err != nil {
		return err
	}

	// as each layer is extracted, take the output binary and write it to disk
	opts.TarEntryCallback = func(hdr *tar.Header, layer extract.LayerInfo, r io.Reader) (bool, error) {
		// ensure we don't process the same mapping twice due to programmer error
		target, ok := func() (extractTarget, bool) {
			extractLock.Lock()
			defer extractLock.Unlock()
			target, ok := targetsByName[layer.Mapping.Name]
			return target, ok
		}()
		if !ok {
			return false, fmt.Errorf("unable to find target with mapping name %s", layer.Mapping.Name)
		}

		// open the file
		f, err := os.OpenFile(layer.Mapping.To, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			return false, err
		}

		// if we need to write an archive, wrap the file appropriately to create a single
		// entry
		var w io.Writer = f

		bw := bufio.NewWriterSize(w, 16*1024)
		w = bw

		var hash hash.Hash
		closeFn := func() error { return nil }
		if target.AsArchive {
			text := strings.Replace(target.Readme, `\u0060`, "`", -1)
			hash = hashFn()
			w = io.MultiWriter(hash, w)
			if target.AsZip {
				klog.V(2).Infof("Writing %s as a ZIP archive %s", hdr.Name, layer.Mapping.To)
				zw := zip.NewWriter(w)

				if len(text) > 0 {
					text = strings.Replace(text, "\n", "\r\n", -1)
					zh := &zip.FileHeader{
						Method:             zip.Deflate,
						Name:               "README.md",
						UncompressedSize64: uint64(len(text)),
						Modified:           hdr.ModTime,
					}
					zh.SetMode(os.FileMode(0755))

					fw, err := zw.CreateHeader(zh)
					if err != nil {
						return false, err
					}
					if _, err := fmt.Fprint(fw, text); err != nil {
						return false, err
					}
				}

				zh := &zip.FileHeader{
					Method:             zip.Deflate,
					Name:               target.Command + ".exe",
					UncompressedSize64: uint64(hdr.Size),
					Modified:           hdr.ModTime,
				}
				zh.SetMode(os.FileMode(0755))

				fw, err := zw.CreateHeader(zh)
				if err != nil {
					return false, err
				}

				w = fw
				closeFn = func() error { return zw.Close() }

			} else {
				klog.V(2).Infof("Writing %s as a tar.gz archive %s", hdr.Name, layer.Mapping.To)
				gw, err := gzip.NewWriterLevel(w, 3)
				if err != nil {
					return false, err
				}
				tw := tar.NewWriter(gw)

				if len(text) > 0 {
					if err := tw.WriteHeader(&tar.Header{
						Name:     "README.md",
						Mode:     int64(os.FileMode(0644).Perm()),
						Size:     int64(len(text)),
						Typeflag: tar.TypeReg,
						ModTime:  hdr.ModTime,
					}); err != nil {
						return false, err
					}
					if _, err := fmt.Fprint(tw, text); err != nil {
						return false, err
					}
				}

				if err := tw.WriteHeader(&tar.Header{
					Name:     target.Command,
					Mode:     int64(os.FileMode(0755).Perm()),
					Size:     hdr.Size,
					Typeflag: tar.TypeReg,
					ModTime:  hdr.ModTime,
				}); err != nil {
					return false, err
				}

				w = tw
				closeFn = func() error {
					for _, link := range target.LinkTo {
						if err := tw.WriteHeader(&tar.Header{
							Name:     link,
							Mode:     int64(os.FileMode(0755).Perm()),
							Size:     0,
							Typeflag: tar.TypeLink,
							ModTime:  hdr.ModTime,
							Linkname: target.Command,
						}); err != nil {
							return err
						}
					}
					if err := tw.Close(); err != nil {
						return err
					}
					return gw.Close()
				}
			}
		}

		// copy the input to disk
		replacements := []replacement{}
		if target.InjectReleaseImage {
			replacements = append(replacements, replacement{
				name:   "release image",
				marker: append([]byte{0}, []byte(releaseImageMarker[1:])...),
				value:  exactReleaseImage,
			})
		}
		if target.InjectReleaseVersion {
			replacements = append(replacements, replacement{
				name:   "release version",
				marker: append([]byte{0}, []byte(releaseVersionMarker[1:])...),
				value:  releaseName,
			})
		}
		if target.InjectReleaseArchitecture {
			replacements = append(replacements, replacement{
				name:   "release architecture",
				marker: append([]byte{0}, []byte(releaseArchitectureMarker[1:])...),
				value:  releaseArchitecture,
			})
		}
		err = copyAndReplace(w, r, 4*1024, replacements, target.Command)
		if err != nil {
			closeFn()
			f.Close()
			os.Remove(f.Name())
			return false, err
		}

		// ensure the file is written to disk
		if err := closeFn(); err != nil {
			return false, err
		}
		if err := bw.Flush(); err != nil {
			return false, err
		}
		if err := f.Close(); err != nil {
			return false, err
		}
		if err := os.Chtimes(f.Name(), hdr.ModTime, hdr.ModTime); err != nil {
			klog.V(2).Infof("Unable to set extracted file modification time: %v", err)
		}

		if (target.InjectReleaseVersion || target.InjectReleaseImage || target.InjectReleaseArchitecture) && target.SignMachOBinary {
			if err = codesign.ResignMacho(layer.Mapping.To, target.AsArchive, target.Command, target.LinkTo); err != nil {
				klog.Infof("Unable to resign macho binaries:  %v", err)
			} else {
				if target.AsArchive {
					// Since we rewrite tarball after signing mach-o files in darwin/arm64,
					// we should reflect the modified hash sum of this tarball to prevent mismatches.
					h := hashFn()
					archived, err := os.Open(layer.Mapping.To)
					if err != nil {
						return false, err
					}
					if _, err = io.Copy(h, archived); err != nil {
						archived.Close()
						return false, err
					}
					hash = h
					archived.Close()
				}
			}
		}

		func() {
			extractLock.Lock()
			defer extractLock.Unlock()
			delete(targetsByName, layer.Mapping.Name)
			if hash != nil {
				hashByTargetName[layer.Mapping.To] = hex.EncodeToString(hash.Sum(nil))
			}
		}()

		return false, nil
	}
	if err := opts.Run(); err != nil {
		return err
	}

	if willArchive {
		buf := &bytes.Buffer{}
		fmt.Fprint(buf, heredoc.Doc(`
			Client tools for OpenShift
			--------------------------

			These archives contain the client tooling for [OpenShift](https://docs.redhat.com/en/documentation/openshift_container_platform/).

			To verify the contents of this directory, use the 'gpg' and 'shasum' tools to
			ensure the archives you have downloaded match those published from this location.

			The openshift-install binary has been preconfigured to install the following release:

			---

		`))
		if err := describeReleaseInfo(buf, release, false, false, true, false); err != nil {
			return err
		}
		filename := "release.txt"
		if err := os.WriteFile(filepath.Join(dir, filename), buf.Bytes(), 0644); err != nil {
			return err
		}
		hash := hashFn()
		hash.Write(buf.Bytes())
		hashByTargetName[filename] = hex.EncodeToString(hash.Sum(nil))
	}

	// write a checksum of the tar files to disk as sha256sum.txt.asc
	if len(hashByTargetName) > 0 {
		var keys []string
		for k := range hashByTargetName {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var lines []string
		for _, k := range keys {
			hash := hashByTargetName[k]
			lines = append(lines, fmt.Sprintf("%s  %s", hash, filepath.Base(k)))
		}
		// ensure a trailing newline
		if len(lines[len(lines)-1]) != 0 {
			lines = append(lines, "")
		}
		// write the content manifest
		data := []byte(strings.Join(lines, "\n"))
		filename := "sha256sum.txt"
		if err := os.WriteFile(filepath.Join(dir, filename), data, 0644); err != nil {
			return fmt.Errorf("unable to write checksum file: %v", err)
		}
		// sign the content manifest
		if signer != nil {
			buf := &bytes.Buffer{}
			if err := openpgp.ArmoredDetachSign(buf, signer, bytes.NewBuffer(data), nil); err != nil {
				return fmt.Errorf("unable to sign the sha256sum.txt file: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, filename+".asc"), buf.Bytes(), 0644); err != nil {
				return fmt.Errorf("unable to write signed manifest: %v", err)
			}
		}
	}

	// if we did not process some targets, report that to the user and error if necessary
	if len(targetsByName) > 0 {
		var missing []string
		for _, target := range targetsByName {
			if target.NewArch {
				continue
			}
			if command == "" && (strings.Contains(target.Mapping.From, "rhel9") || strings.Contains(target.Mapping.From, "rhel8")) {
				// if user explicitly wants to extract oc.rhel9(or installer.rhel9) via --command=oc.rhel9 and
				// if release does not have this binary, we can safely return error.
				// On the other hand, if user wants to extract all the tooling in older versions via --tools flag,
				// we shouldn't print any error indicating that oc.rhel9 does not exist in this release payload.
				continue
			}
			missing = append(missing, target.Mapping.From)
		}
		sort.Strings(missing)
		if len(missing) == 1 {
			return fmt.Errorf("image did not contain %s", missing[0])
		}
		if len(missing) > 1 {
			return fmt.Errorf("unable to find multiple files: %s", strings.Join(missing, ", "))
		}
	}

	return nil
}

const (
	// releaseImageMarker is the placeholder within a binary for the release image pullspec.
	releaseImageMarker = "!_RELEASE_IMAGE_LOCATION_\x00XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX\x00"
	// releaseVersionMarker is the placeholder within a binary for the release image version name string.
	releaseVersionMarker = "!_RELEASE_VERSION_LOCATION_\x00XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX\x00"
	// releaseArchitectureMarker is the placeholder within a binary for the list of architectures the release image supports.
	releaseArchitectureMarker = "!_RELEASE_ARCHITECTURE_LOCATION_\x00XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX\x00"
)

type replacement struct {
	name   string
	marker []byte
	value  string
}

// copyAndReplace performs a targeted replacement for binaries that
// contain special marker strings, replacing the first occurrence of each
// marker with a new string and a NUL terminating byte.  It returns an error
// if any replacement is not performed, since the resulting binary would still
// contain the raw placeholder and be unusable.
func copyAndReplace(w io.Writer, r io.Reader, bufferSize int, replacements []replacement, name string) error {
	if len(replacements) == 0 {
		_, err := io.Copy(w, r)
		return err
	}

	longestMarker := 0
	for _, replacement := range replacements {
		if len(replacement.value) > len(replacement.marker)-1 {
			return fmt.Errorf("the %s value has %d bytes, but the maximum replacement length is %d", replacement.name, len(replacement.value), len(replacement.marker)-1)
		}

		if len(replacement.marker) > longestMarker {
			longestMarker = len(replacement.marker)
			if bufferSize < longestMarker {
				return fmt.Errorf("the buffer size must be greater than %d bytes to find %s", len(replacement.marker), replacement.name)
			}
		}
	}

	offset := 0
	buf := make([]byte, bufferSize)
	remaining := len(replacements)
	matches := make([]bool, remaining)

	for {
		n, err := io.ReadFull(r, buf[offset:])

		// search in the buffer for the expected match
		end := offset + n
		if n > 0 {
			for i, matched := range matches {
				if !matched {
					replacement := replacements[i]
					index := bytes.Index(buf[:end], replacement.marker)
					if index != -1 {
						klog.V(2).Infof("Found match for %s at %d (len=%d, offset=%d, n=%d)", replacements[i].name, index, len(buf), offset, n)
						// the replacement starts at the beginning of the match, contains the replacement value and a terminating NUL byte
						copy(buf[index:index+len(replacement.value)], []byte(replacement.value))
						buf[index+len(replacement.value)] = 0x00
						matches[i] = true
						remaining -= 1
					}
				}
			}
		}

		// write everything that we have already searched (excluding the end of the buffer that will
		// be checked next pass)
		writeTo := end - longestMarker
		if writeTo < 0 {
			writeTo = 0
		}
		if remaining == 0 || err != nil {
			writeTo = end
		}
		offset = 0
		for offset < writeTo {
			n, wErr := w.Write(buf[offset:writeTo])
			if wErr != nil {
				return wErr
			}
			offset += n
		}

		if err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				remainingNames := make([]string, 0, len(replacements))
				for i, matched := range matches {
					if !matched {
						remainingNames = append(remainingNames, replacements[i].name)
					}
				}
				sort.Strings(remainingNames)
				if len(remainingNames) > 0 {
					// A required marker was not found and replaced. Returning the
					// partially-written binary would leave the raw placeholder in
					// place (e.g. the release version/image/architecture), which
					// makes the extracted binary crash when run. Fail loudly so the
					// caller does not hand back a corrupt binary. See OCPBUGS-120725.
					return fmt.Errorf("unable to make all expected replacements in %s; remaining: %s", name, strings.Join(remainingNames, ", "))
				}
				return nil
			}
			return err
		}

		// once we match each replacement, we can copy the rest of the file without processing
		if remaining == 0 {
			_, err := io.Copy(w, r)
			return err
		}

		// ensure the beginning of the buffer matches the end of the current buffer so that we
		// can search for matches that span buffers
		copy(buf[:writeTo], buf[writeTo:end])
		offset = end - writeTo
	}

}

// reportedClientVersion returns the version of the release this 'oc' was extracted from,
// falling back to the version it was built from. It returns "unknown" rather than an error
// when neither can be determined.
func reportedClientVersion() string {
	clientVersion, reportedVersion, err := version.ExtractVersion()
	if err != nil {
		klog.Warningf("Failed to determine the version of this 'oc': %v", err)
		return "unknown"
	}
	if reportedVersion == "" {
		reportedVersion = clientVersion.String()
	}
	if reportedVersion == "" {
		return "unknown"
	}
	return reportedVersion
}

// sameMinorVersion returns true when a and b are semantic versions sharing a major and
// minor version. It returns false when either of them cannot be parsed, so that callers
// report a possible difference instead of assuming the two match.
func sameMinorVersion(a, b string) bool {
	parsedA, err := semver.ParseTolerant(a)
	if err != nil {
		klog.V(2).Infof("Failed to parse %q as a semantic version: %v", a, err)
		return false
	}
	parsedB, err := semver.ParseTolerant(b)
	if err != nil {
		klog.V(2).Infof("Failed to parse %q as a semantic version: %v", b, err)
		return false
	}
	return parsedA.Major == parsedB.Major && parsedA.Minor == parsedB.Minor
}

// capabilitySetMayDifferMessages returns the warnings to report when the capability sets
// used to decide manifest inclusion were defined by a minor version other than the one of
// the release being extracted, which makes them possibly inaccurate for that release:
//
//   - when the baseline capability set is vCurrent, the set of enabled capabilities may
//     differ, because capabilities the newer minor version adds to vCurrent are implicitly
//     enabled on update, and
//   - the set of known capabilities may differ, because the newer minor version may define
//     capabilities the older one has never heard of.
//
// capabilities is the baseline selection the capability sets were derived from; a nil
// capabilities, or an empty baselineCapabilitySet, means vCurrent, matching the cluster's
// own default. source names where the capability sets came from, e.g. "this 'oc'", and
// sourceVersion is the minor version that defined them; it may be "unknown" or otherwise
// unparseable when it could not be determined. targetVersion is the version of the
// release being extracted, and may be empty or a non-semver value when it could not be
// determined; in either case the messages avoid claiming a definite difference.
func capabilitySetMayDifferMessages(capabilities *configv1.ClusterVersionCapabilitiesSpec, source, sourceVersion, targetVersion string) []string {
	if targetVersion != "" && sameMinorVersion(sourceVersion, targetVersion) {
		return nil
	}

	reason := fmt.Sprintf("the version of the release being extracted is unknown, and it may not be the same minor version as %s (%s)", source, sourceVersion)
	if targetVersion != "" {
		if _, err := semver.ParseTolerant(sourceVersion); err != nil {
			// sameMinorVersion returned false because the source version could not be
			// told apart from the target, not because they are known to differ.
			reason = fmt.Sprintf("the version of %s cannot be determined, and the %s release being extracted may not be the same minor version", source, targetVersion)
		} else if _, err := semver.ParseTolerant(targetVersion); err != nil {
			// Same reasoning for the target: we cannot tell the two minor versions
			// apart, so don't claim they differ.
			reason = fmt.Sprintf("the version of the release being extracted (%q) cannot be parsed, and it may not be the same minor version as %s (%s)", targetVersion, source, sourceVersion)
		} else {
			reason = fmt.Sprintf("the %s release being extracted is not the same minor version as %s (%s)", targetVersion, source, sourceVersion)
		}
	}

	var messages []string
	baseline := configv1.ClusterVersionCapabilitySetCurrent
	if capabilities != nil && capabilities.BaselineCapabilitySet != "" {
		baseline = capabilities.BaselineCapabilitySet
	}
	if baseline == configv1.ClusterVersionCapabilitySetCurrent {
		messages = append(messages, fmt.Sprintf("Because %s, the actual %s capability set may differ.", reason, baseline))
	}
	return append(messages, fmt.Sprintf("Because %s, the known capability set may differ.", reason))
}

// logCapabilitySetMayDiffer logs capabilitySetMayDifferMessages. The messages are
// informational: an inaccurate capability set only means that manifests may be included or
// excluded when the eventual cluster would decide otherwise, so nothing here blocks the
// extraction.
func logCapabilitySetMayDiffer(capabilities *configv1.ClusterVersionCapabilitiesSpec, source, sourceVersion, targetVersion string) {
	for _, message := range capabilitySetMayDifferMessages(capabilities, source, sourceVersion, targetVersion) {
		klog.Info(message)
	}
}

// findClusterIncludeConfigFromInstallConfig derives the inclusion configuration from an
// install-config, for a cluster that does not exist yet. It also returns the platform the
// install-config declares, which oc uses to select CredentialsRequests and which
// library-go's filters do not cover.
func findClusterIncludeConfigFromInstallConfig(installConfigPath string, files []extractedFile, releaseVersion string) (manifest.InclusionConfiguration, string, error) {
	config := manifest.InclusionConfiguration{}
	var platform string

	installConfigBytes, err := os.ReadFile(installConfigPath)
	if err != nil {
		return config, platform, err
	}

	data := installConfig{}

	if err := yaml.Unmarshal(installConfigBytes, &data); err != nil {
		return config, platform, fmt.Errorf("failed to parse %s: %w", installConfigPath, err)
	}

	if data.APIVersion != "v1" {
		return config, platform, fmt.Errorf("unrecognized %s API version: %q (expected %q)", installConfigPath, data.APIVersion, "v1")
	}

	config.RequiredFeatureSet = ptr.To(string(data.FeatureSet))
	config.Profile = ptr.To(manifest.DefaultClusterProfile) // assumption, but there's no install-config data about profile to give us more insight
	for key := range data.Platform {
		platform = key
	}

	if data.Capabilities != nil {
		config.Capabilities = &configv1.ClusterVersionCapabilitiesStatus{}
		if enabled, ok := configv1.ClusterVersionCapabilitySets[data.Capabilities.BaselineCapabilitySet]; !ok {
			return config, platform, fmt.Errorf("unrecognized baselineCapabilitySet %q", data.Capabilities.BaselineCapabilitySet)
		} else {
			config.Capabilities.EnabledCapabilities = append(config.Capabilities.EnabledCapabilities, enabled...)
		}
		config.Capabilities.EnabledCapabilities = append(config.Capabilities.EnabledCapabilities, data.Capabilities.AdditionalEnabledCapabilities...)

		// The capability sets come from the openshift/api this 'oc' was compiled against,
		// so they are the ones its own minor version defines.
		logCapabilitySetMayDiffer(data.Capabilities, "this 'oc'", reportedClientVersion(), releaseVersion)
		config.Capabilities.KnownCapabilities = configv1.KnownClusterVersionCapabilities
	}

	// Extract enabled feature gates from release image
	enabledFeatureGates, releaseMajorVersion, err := extractFeatureGatesFromFiles(files, string(data.FeatureSet), *config.Profile)
	if err != nil {
		// Log error but don't fail
		// In this case all manifests will be included
		klog.Warningf("Failed to extract feature gates from release: %v", err)
	} else {
		config.EnabledFeatureGates = enabledFeatureGates
		config.MajorVersion = releaseMajorVersion
	}

	return config, platform, nil
}

// releasePayloadFetcher retrieves the files of a release payload, given the pull
// specification of the release image holding it. *ExtractOptions implements it by running
// a second extraction with the settings of the extraction in progress.
type releasePayloadFetcher interface {
	ReleasePayloadFiles(image string) ([]extractedFile, error)
}

// findClusterIncludeConfig derives the inclusion configuration from a connected cluster.
// files are the files of the release payload being extracted, and payloads fetches the
// payload of the release the cluster is currently running, both of which are needed to
// work out the capabilities that an update would implicitly enable.
//
// It also returns the cluster's platform, which oc uses to select CredentialsRequests and
// which library-go's filters do not cover.
func findClusterIncludeConfig(ctx context.Context, restConfig *rest.Config, releaseVersion string, files []extractedFile, payloads releasePayloadFetcher) (manifest.InclusionConfiguration, string, error) {
	config := manifest.InclusionConfiguration{}
	var platform string

	client, err := configv1client.NewForConfig(restConfig)
	if err != nil {
		return config, platform, err
	}

	var currentVersion, currentImage string
	if clusterVersion, err := client.ClusterVersions().Get(ctx, "version", metav1.GetOptions{}); err != nil {
		return config, platform, err
	} else {
		currentImage = clusterVersion.Status.Desired.Image
		config.Overrides = clusterVersion.Spec.Overrides
		config.Capabilities = &clusterVersion.Status.Capabilities

		currentVersion = clusterVersion.Status.Desired.Version

		// The capability sets come from the cluster's ClusterVersion status, so they are
		// the ones its own minor version defines. currentVersion is the desired version:
		// mid-update it can run a minor release ahead of the CVO computing the status,
		// but it is the same signal this function already uses for feature gates and the
		// 4.13 special-case, and these messages are informational, so we stay consistent
		// with that rather than introduce a second notion of the cluster's version.
		logCapabilitySetMayDiffer(clusterVersion.Spec.Capabilities, "the connected cluster", currentVersion, releaseVersion)
	}

	if featureGate, err := client.FeatureGates().Get(ctx, "cluster", metav1.GetOptions{}); err != nil {
		return config, platform, err
	} else {
		config.RequiredFeatureSet = ptr.To(string(featureGate.Spec.FeatureSet))

		featureGates := sets.Set[string]{}
		for _, gate := range featureGate.Status.FeatureGates {
			if gate.Version == currentVersion {
				for _, enabled := range gate.Enabled {
					featureGates.Insert(string(enabled.Name))
				}
			}
		}

		config.EnabledFeatureGates = featureGates
	}

	parsedVersion, err := semver.Parse(currentVersion)
	if err != nil {
		return config, platform, err
	}
	config.MajorVersion = ptr.To(parsedVersion.Major)

	if infrastructure, err := client.Infrastructures().Get(ctx, "cluster", metav1.GetOptions{}); err != nil {
		return config, platform, err
	} else if infrastructure.Status.PlatformStatus == nil {
		return config, platform, fmt.Errorf("cluster infrastructure does not declare status.platformStatus: %v", infrastructure.Status)
	} else {
		platform = strings.ToLower(string(infrastructure.Status.PlatformStatus.Type))
	}

	appsClient, err := appsv1client.NewForConfig(restConfig)
	if err != nil {
		return config, platform, err
	}

	if deployment, err := appsClient.Deployments("openshift-cluster-version").Get(ctx, "cluster-version-operator", metav1.GetOptions{}); err != nil {
		return config, platform, err
	} else {
		for _, container := range deployment.Spec.Template.Spec.Containers {
			for _, env := range container.Env {
				if env.Name == "CLUSTER_PROFILE" {
					config.Profile = ptr.To(env.Value)
					break
				}
			}
		}
	}

	// Extraction is still useful without this, with the same accuracy it had before the
	// cluster's implicitly enabled capabilities were taken into account, so a failure here
	// is reported rather than returned.
	if err := addImplicitlyEnabledCapabilities(&config, files, currentVersion, currentImage, payloads); err != nil {
		klog.Warningf("Unable to determine the capabilities that updating to the extracted release would implicitly enable, so manifests belonging to them may be missing: %v", err)
	}

	return config, platform, nil
}

func newIncluder(config manifest.InclusionConfiguration) includer {
	return func(m *manifest.Manifest) error {
		return m.Include(config.ExcludeIdentifier, config.RequiredFeatureSet, config.Profile, config.Capabilities, config.Overrides, config.EnabledFeatureGates, config.MajorVersion)
	}
}

// reconciledManifests returns the manifests of a release payload that a cluster described
// by config reconciles, applying every filter in config but two: capability enablement
// and overrides.
//
// Filtering at all is needed because the comparison reads a manifest present in both
// payloads as something the cluster reconciles, and concludes that the capability the
// newer release gives it is implicitly enabled. Unfiltered, a manifest the cluster never
// reconciles is read the same way. One carrying an include.release.openshift.io
// annotation for a cluster profile other than this cluster's, for instance, would report
// a capability that the update does not enable.
//
// Filtering by these particular rules is needed because they are the ones the
// cluster-version-operator applies to every manifest as it loads a payload, in
// pkg/payload.LoadUpdate, and oc is predicting what that operator will do. Filtering
// more, or less, than it does would predict a cluster that does not exist.
//
// The two exceptions follow from that same principle. Capability enablement is left to
// the caller because it is the question the comparison asks, and the operator defers it
// in the same way, from load to apply. Overrides are left out because the operator's load
// does not consider them: an unmanaged resource is not reconciled, so arguably it should
// not imply a capability, but the operator counts it, and oc predicting what the cluster
// will do is worth more than oc being right about what it should do.
//
// https://github.com/openshift/cluster-version-operator/blob/6758ea6eef52b8a683914748243405624e73627c/pkg/payload/payload.go#L222
func reconciledManifests(files []extractedFile, config *manifest.InclusionConfiguration, majorVersion *uint64) []manifest.Manifest {
	var manifests []manifest.Manifest
	for _, file := range files {
		for i := range file.manifests {
			if err := file.manifests[i].Include(config.ExcludeIdentifier, config.RequiredFeatureSet, config.Profile, nil, nil, config.EnabledFeatureGates, majorVersion); err != nil {
				klog.V(4).Infof("Excluding %s from the capability comparison: %v", file.manifests[i].String(), err)
				continue
			}
			manifests = append(manifests, file.manifests[i])
		}
	}
	return manifests
}

// releaseMetadataVersion returns the version a release payload reports for itself in its
// release-metadata file.
func releaseMetadataVersion(files []extractedFile) (semver.Version, error) {
	releaseMetadata := struct {
		Version string `json:"version"`
	}{}

	for _, file := range files {
		if file.name != "release-metadata" {
			continue
		}
		if err := json.Unmarshal(file.rawData, &releaseMetadata); err != nil {
			return semver.Version{}, fmt.Errorf("unable to load release metadata from release payload: %w", err)
		}
	}

	if releaseMetadata.Version == "" {
		return semver.Version{}, fmt.Errorf("release metadata version is empty")
	}

	parsedVersion, err := semver.Parse(releaseMetadata.Version)
	if err != nil {
		return semver.Version{}, fmt.Errorf("failed to parse release metadata version %s: %w", releaseMetadata.Version, err)
	}

	return parsedVersion, nil
}

// addImplicitlyEnabledCapabilities adds to capabilities the ones that a cluster running
// the release in currentImage would implicitly enable by updating to the release whose
// payload is updateFiles. A capability is implicitly enabled when a manifest the cluster
// already reconciles joins that capability in the newer release: the cluster keeps
// reconciling the manifest, so the capability comes along with it, whether or not the
// cluster ever asked for it.
//
// Without this, such manifests are excluded from the extraction although the updated
// cluster would reconcile them, which is what OCPBUGS-25869 reported for the image
// registry's CredentialsRequest on a 4.13 to 4.14 update.
//
// The payload of the running release has to be fetched to work this out, so nothing is
// fetched when the cluster already runs the version of the release being extracted: there
// is no update then, and no capability can be implicitly enabled. Versions are compared
// rather than payloads, which is a shortcut: two payloads can carry the same version, and
// a cluster running one of those while the other is extracted is told about no implicitly
// enabled capability. Establishing that two payloads are the same would mean resolving
// both references to a digest, which is more than this shortcut costs.
func addImplicitlyEnabledCapabilities(
	config *manifest.InclusionConfiguration,
	updateFiles []extractedFile,
	currentVersion string,
	currentImage string,
	payloads releasePayloadFetcher,
) error {
	capabilities := config.Capabilities
	if capabilities == nil {
		return fmt.Errorf("the cluster does not report ClusterVersion status.capabilities")
	}

	updateVersion, err := releaseMetadataVersion(updateFiles)
	if err != nil {
		return fmt.Errorf("unable to determine the version of the release being extracted: %w", err)
	}

	if updateVersion.String() == currentVersion {
		klog.V(2).Infof("The cluster is already running %s, so updating to it implicitly enables no capability.", currentVersion)
		return nil
	}

	if currentImage == "" {
		return fmt.Errorf("the cluster does not report ClusterVersion status.desired.image")
	}

	klog.V(2).Infof("Reading the manifests of %s, the release the cluster is currently running, to compare its capabilities with %s.", currentImage, updateVersion)
	currentFiles, err := payloads.ReleasePayloadFiles(currentImage)
	if err != nil {
		return fmt.Errorf("unable to read the payload of the release the cluster is running, %s: %w", currentImage, err)
	}

	currentPayloadVersion, err := releaseMetadataVersion(currentFiles)
	if err != nil {
		return fmt.Errorf("unable to determine the version of the release the cluster is running: %w", err)
	}

	// Mirrors the cluster-version-operator's own call, which passes the cluster's
	// capabilities and feature gates for both payloads and differs only in the major
	// version, because the manifests it passes have already been filtered on everything
	// but capability enablement when their payload was loaded.
	implicitlyEnabled := manifest.GetImplicitlyEnabledCapabilities(
		reconciledManifests(updateFiles, config, ptr.To(updateVersion.Major)),
		reconciledManifests(currentFiles, config, ptr.To(currentPayloadVersion.Major)),
		manifest.InclusionConfiguration{
			Capabilities:        capabilities,
			EnabledFeatureGates: config.EnabledFeatureGates,
			MajorVersion:        ptr.To(updateVersion.Major),
		},
		manifest.InclusionConfiguration{
			Capabilities:        capabilities,
			EnabledFeatureGates: config.EnabledFeatureGates,
			MajorVersion:        ptr.To(currentPayloadVersion.Major),
		},
		nil,
	)

	if implicitlyEnabled.Len() == 0 {
		klog.V(2).Infof("Updating from %s to %s implicitly enables no capability.", currentPayloadVersion, updateVersion)
		return nil
	}

	klog.Infof("Updating from %s to %s implicitly enables these capabilities: %s", currentPayloadVersion, updateVersion, sets.List(implicitlyEnabled))
	capabilities.EnabledCapabilities = appendMissingCapabilities(capabilities.EnabledCapabilities, implicitlyEnabled)
	capabilities.KnownCapabilities = appendMissingCapabilities(capabilities.KnownCapabilities, implicitlyEnabled)

	return nil
}

// appendMissingCapabilities returns capabilities followed by the members of add that it
// does not already contain, in sorted order.
func appendMissingCapabilities(capabilities []configv1.ClusterVersionCapability, add sets.Set[configv1.ClusterVersionCapability]) []configv1.ClusterVersionCapability {
	missing := add.Difference(sets.New(capabilities...))
	return append(capabilities, sets.List(missing)...)
}

// extractFeatureGatesFromFiles extracts FeatureGate manifests from the release payload
// cached files and returns the set of enabled feature gates for the specified version and profile.
func extractFeatureGatesFromFiles(files []extractedFile, featureSet, profile string) (sets.Set[string], *uint64, error) {
	enabledFeatureGates := sets.Set[string]{}

	featureGateManifests := []configv1.FeatureGate{}

	parsedVersion, err := releaseMetadataVersion(files)
	if err != nil {
		return enabledFeatureGates, nil, err
	}

	for _, file := range files {
		// Process each manifest in the file
		for _, m := range file.manifests {
			if m.GVK.Group == "config.openshift.io" && m.GVK.Version == "v1" && m.GVK.Kind == "FeatureGate" {
				// Extract feature gate data
				featureGate := &configv1.FeatureGate{}
				if err := k8sruntime.DefaultUnstructuredConverter.FromUnstructured(m.Obj.Object, featureGate); err != nil {
					klog.V(4).Infof("Failed to convert FeatureGate %s: %v", file.name, err)
					continue
				}

				featureGateManifests = append(featureGateManifests, *featureGate)
			}
		}
	}

	for _, featureGate := range featureGateManifests {
		if !appliesToVersion(&featureGate, parsedVersion.Major) ||
			!appliesToClusterProfile(&featureGate, profile) ||
			!appliesToFeatureSet(&featureGate, featureSet) {
			continue
		}

		// There will only be a single version in the feature gate manifests.
		for _, featuregateVersion := range featureGate.Status.FeatureGates {
			for _, enabled := range featuregateVersion.Enabled {
				enabledFeatureGates.Insert(string(enabled.Name))
			}
		}
	}

	klog.V(4).Infof("Successfully extracted %d feature gates for version %s", enabledFeatureGates.Len(), parsedVersion)
	return enabledFeatureGates, ptr.To(parsedVersion.Major), nil
}

func appliesToClusterProfile(featureGate *configv1.FeatureGate, profile string) bool {
	annotations := featureGate.ObjectMeta.Annotations

	// The feature gate manifests in the payload use a special version of the annotation
	// with a value of "false-except-for-the-config-operator" so that CVO ignores them,
	// but they are applied by config operator instead.
	return annotations[fmt.Sprintf("include.release.openshift.io/%s", profile)] == "false-except-for-the-config-operator"
}

func appliesToFeatureSet(featureGate *configv1.FeatureGate, featureSet string) bool {
	if featureSet == "" {
		// The empty feature set means "Default".
		featureSet = "Default"
	}

	annotations := featureGate.ObjectMeta.Annotations

	return annotations["release.openshift.io/feature-set"] == featureSet
}

func appliesToVersion(featureGate *configv1.FeatureGate, major uint64) bool {
	annotations := featureGate.ObjectMeta.Annotations

	versions, ok := annotations["release.openshift.io/major-version"]
	if !ok {
		// No version annotation means it'll apply to all versions.
		return true
	}

	for _, v := range strings.Split(versions, ",") {
		if strings.TrimSpace(v) == strconv.FormatUint(major, 10) {
			return true
		}
	}

	return false
}
