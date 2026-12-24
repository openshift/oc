package rendercertchain

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	pkiv1 "github.com/openshift/api/pki/v1"
	pkiv1client "github.com/openshift/client-go/pki/clientset/versioned/typed/pki/v1"
)

// Snapshot is a point-in-time read of every pki.openshift.io/v1 resource the
// renderer understands. All of these resources are cluster scoped.
type Snapshot struct {
	SigningCertificateDefinitions []pkiv1.SigningCertificateDefinition
	SigningCertificates           []pkiv1.SigningCertificate
	CABundleDefinitions           []pkiv1.CABundleDefinition
	CABundles                     []pkiv1.CABundle
	LeafCertificateDefinitions    []pkiv1.LeafCertificateDefinition
	LeafCertificates              []pkiv1.LeafCertificate
}

// IsEmpty reports whether the snapshot contains no pki.openshift.io/v1 objects
// at all. A cluster without the ClusterWideCertRotation feature gate enabled
// produces an empty snapshot.
func (s *Snapshot) IsEmpty() bool {
	return len(s.SigningCertificateDefinitions) == 0 &&
		len(s.SigningCertificates) == 0 &&
		len(s.CABundleDefinitions) == 0 &&
		len(s.CABundles) == 0 &&
		len(s.LeafCertificateDefinitions) == 0 &&
		len(s.LeafCertificates) == 0
}

// LoadFromCluster lists every pki.openshift.io/v1 resource, optionally
// restricted by a label selector.
func LoadFromCluster(ctx context.Context, client pkiv1client.PkiV1Interface, labelSelector string) (*Snapshot, error) {
	opts := metav1.ListOptions{LabelSelector: labelSelector}
	snapshot := &Snapshot{}

	signerDefs, err := client.SigningCertificateDefinitions().List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("listing signingcertificatedefinitions: %w", err)
	}
	snapshot.SigningCertificateDefinitions = signerDefs.Items

	signers, err := client.SigningCertificates().List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("listing signingcertificates: %w", err)
	}
	snapshot.SigningCertificates = signers.Items

	bundleDefs, err := client.CABundleDefinitions().List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("listing cabundledefinitions: %w", err)
	}
	snapshot.CABundleDefinitions = bundleDefs.Items

	bundles, err := client.CABundles().List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("listing cabundles: %w", err)
	}
	snapshot.CABundles = bundles.Items

	leafDefs, err := client.LeafCertificateDefinitions().List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("listing leafcertificatedefinitions: %w", err)
	}
	snapshot.LeafCertificateDefinitions = leafDefs.Items

	leaves, err := client.LeafCertificates().List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("listing leafcertificates: %w", err)
	}
	snapshot.LeafCertificates = leaves.Items

	return snapshot, nil
}

// LoadFromPath reads pki.openshift.io/v1 manifests from a file or, recursively,
// from a directory of files. Non-pki objects and unparseable files are skipped
// so that a directory of mixed cluster dumps - for example an openshift/origin
// resourcewatch repository - can be pointed at directly.
func LoadFromPath(path string) (*Snapshot, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}

	var files []string
	if info.IsDir() {
		err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			switch strings.ToLower(filepath.Ext(p)) {
			case ".yaml", ".yml", ".json":
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	} else {
		files = []string{path}
	}

	snapshot := &Snapshot{}
	var errs []error
	for _, file := range files {
		if err := snapshot.loadFile(file); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", file, err))
		}
	}
	if len(errs) > 0 {
		return nil, utilerrors.NewAggregate(errs)
	}
	return snapshot, nil
}

func (s *Snapshot) loadFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	decoder := utilyaml.NewYAMLOrJSONDecoder(f, 4096)
	for {
		obj := &unstructured.Unstructured{}
		if err := decoder.Decode(obj); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if len(obj.Object) == 0 {
			continue
		}
		if err := s.add(obj); err != nil {
			return err
		}
	}
}

// add routes a single decoded document into the snapshot. Lists are expanded.
// Objects outside pki.openshift.io/v1 are ignored rather than rejected.
// TypeMeta is cleared so that a snapshot loaded from disk compares equal to the
// same snapshot listed from a cluster, where list items carry no TypeMeta.
func (s *Snapshot) add(obj *unstructured.Unstructured) error {
	gvk := obj.GroupVersionKind()

	// Expand any list, including a core v1 List holding pki objects.
	if strings.HasSuffix(gvk.Kind, "List") {
		items, found, err := unstructured.NestedSlice(obj.Object, "items")
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		for i := range items {
			item, ok := items[i].(map[string]interface{})
			if !ok {
				continue
			}
			child := &unstructured.Unstructured{Object: item}
			// A typed list does not repeat apiVersion/kind on its items.
			if child.GetKind() == "" {
				child.SetAPIVersion(obj.GetAPIVersion())
				child.SetKind(strings.TrimSuffix(gvk.Kind, "List"))
			}
			if err := s.add(child); err != nil {
				return err
			}
		}
		return nil
	}

	if gvk.Group != pkiv1.GroupName || gvk.Version != pkiv1.GroupVersion.Version {
		return nil
	}

	switch gvk.Kind {
	case "SigningCertificateDefinition":
		out := pkiv1.SigningCertificateDefinition{}
		if err := fromUnstructured(obj, &out); err != nil {
			return err
		}
		out.TypeMeta = metav1.TypeMeta{}
		s.SigningCertificateDefinitions = append(s.SigningCertificateDefinitions, out)
	case "SigningCertificate":
		out := pkiv1.SigningCertificate{}
		if err := fromUnstructured(obj, &out); err != nil {
			return err
		}
		out.TypeMeta = metav1.TypeMeta{}
		s.SigningCertificates = append(s.SigningCertificates, out)
	case "CABundleDefinition":
		out := pkiv1.CABundleDefinition{}
		if err := fromUnstructured(obj, &out); err != nil {
			return err
		}
		out.TypeMeta = metav1.TypeMeta{}
		s.CABundleDefinitions = append(s.CABundleDefinitions, out)
	case "CABundle":
		out := pkiv1.CABundle{}
		if err := fromUnstructured(obj, &out); err != nil {
			return err
		}
		out.TypeMeta = metav1.TypeMeta{}
		s.CABundles = append(s.CABundles, out)
	case "LeafCertificateDefinition":
		out := pkiv1.LeafCertificateDefinition{}
		if err := fromUnstructured(obj, &out); err != nil {
			return err
		}
		out.TypeMeta = metav1.TypeMeta{}
		s.LeafCertificateDefinitions = append(s.LeafCertificateDefinitions, out)
	case "LeafCertificate":
		out := pkiv1.LeafCertificate{}
		if err := fromUnstructured(obj, &out); err != nil {
			return err
		}
		out.TypeMeta = metav1.TypeMeta{}
		s.LeafCertificates = append(s.LeafCertificates, out)
	}

	return nil
}

func fromUnstructured(src *unstructured.Unstructured, dst interface{}) error {
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(src.Object, dst); err != nil {
		return fmt.Errorf("decoding %s/%s: %w", src.GetKind(), src.GetName(), err)
	}
	return nil
}
