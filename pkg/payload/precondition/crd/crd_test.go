package crd

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/typed/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"

	configv1 "github.com/openshift/api/config/v1"
	"github.com/openshift/library-go/pkg/manifest"

	"github.com/openshift/cluster-version-operator/pkg/payload/precondition"
)

func crdManifest(t *testing.T, name string, annotations map[string]string, versions ...string) manifest.Manifest {
	t.Helper()
	if len(annotations) == 0 {
		annotations = map[string]string{"include.release.openshift.io/self-managed-high-availability": "true"}
	}
	crdVersions := make([]apiextv1.CustomResourceDefinitionVersion, 0, len(versions))
	for index, version := range versions {
		crdVersions = append(crdVersions, apiextv1.CustomResourceDefinitionVersion{
			Name:    version,
			Served:  true,
			Storage: index == len(versions)-1,
		})
	}
	crd := apiextv1.CustomResourceDefinition{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: annotations},
		Spec: apiextv1.CustomResourceDefinitionSpec{
			Group:    "example.com",
			Names:    apiextv1.CustomResourceDefinitionNames{Plural: strings.Split(name, ".")[0]},
			Scope:    "Cluster",
			Versions: crdVersions,
		},
	}
	raw, err := json.Marshal(crd)

	manifests, err := manifest.ParseManifests(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("could not parse CRD manifest: %v", err)
	}
	if len(manifests) != 1 {
		t.Fatalf("expected one manifest, got %d", len(manifests))
	}
	return manifests[0]
}

func liveCRD(name string, storedVersions ...string) *apiextv1.CustomResourceDefinition {
	return &apiextv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status:     apiextv1.CustomResourceDefinitionStatus{StoredVersions: storedVersions},
	}
}

type fakeCRDClient struct {
	crds map[string]*apiextv1.CustomResourceDefinition
}

func (c *fakeCRDClient) CustomResourceDefinitions() apiextclient.CustomResourceDefinitionInterface {
	return &fakeCRDs{crds: c.crds}
}

type fakeCRDs struct {
	apiextclient.CustomResourceDefinitionInterface
	crds map[string]*apiextv1.CustomResourceDefinition
}

func (c *fakeCRDs) Get(_ context.Context, name string, _ metav1.GetOptions) (*apiextv1.CustomResourceDefinition, error) {
	crd, ok := c.crds[name]
	if !ok {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: "apiextensions.k8s.io", Resource: "customresourcedefinitions"}, name)
	}
	return crd.DeepCopy(), nil
}

func newFakeCRDClient(crds ...*apiextv1.CustomResourceDefinition) *fakeCRDClient {
	client := &fakeCRDClient{crds: map[string]*apiextv1.CustomResourceDefinition{}}
	for _, crd := range crds {
		client.crds[crd.Name] = crd
	}
	return client
}

func TestPrecondition(t *testing.T) {
	enabledBaremetal := configv1.ClusterVersionCapabilitiesStatus{
		EnabledCapabilities: []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityBaremetal},
		KnownCapabilities:   []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityBaremetal},
	}
	disabledBaremetal := configv1.ClusterVersionCapabilitiesStatus{
		KnownCapabilities: []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityBaremetal},
	}

	tests := []struct {
		name          string
		manifests     []manifest.Manifest
		liveCRDs      []*apiextv1.CustomResourceDefinition
		capabilities  configv1.ClusterVersionCapabilitiesStatus
		overrides     []configv1.ComponentOverride
		expectedError string
	}{{
		name:      "no conflict",
		manifests: []manifest.Manifest{crdManifest(t, "example.example.com", nil, "v1alpha1", "v1beta1")},
		liveCRDs:  []*apiextv1.CustomResourceDefinition{liveCRD("example.example.com", "v1alpha1", "v1beta1")},
	}, {
		name:          "target version missing from spec",
		manifests:     []manifest.Manifest{crdManifest(t, "example.example.com", nil, "v1alpha1", "v1beta1")},
		liveCRDs:      []*apiextv1.CustomResourceDefinition{liveCRD("example.example.com", "v1beta1", "v1beta2")},
		expectedError: `CustomResourceDefinition example.example.com has stored versions [v1beta2], but the target release only includes spec.versions [v1alpha1 v1beta1]. Something other than the cluster-version operator has modified the CRD. Identify the writer and migrate or remove the stored versions [v1beta2] before updating.`,
	}, {
		name:      "live CRD absent",
		manifests: []manifest.Manifest{crdManifest(t, "example.example.com", nil, "v1alpha1", "v1beta1")},
	}, {
		name:         "manifest excluded by capability",
		manifests:    []manifest.Manifest{crdManifest(t, "example.example.com", map[string]string{"capability.openshift.io/name": "baremetal"}, "v1alpha1")},
		liveCRDs:     []*apiextv1.CustomResourceDefinition{liveCRD("example.example.com", "v1beta2")},
		capabilities: disabledBaremetal,
	}, {
		name:      "manifest unmanaged by an override",
		manifests: []manifest.Manifest{crdManifest(t, "example.example.com", nil, "v1alpha1")},
		liveCRDs:  []*apiextv1.CustomResourceDefinition{liveCRD("example.example.com", "v1beta2")},
		overrides: []configv1.ComponentOverride{{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition", Name: "example.example.com", Unmanaged: true}},
	}, {
		name:      "create-only manifest",
		manifests: []manifest.Manifest{crdManifest(t, "example.example.com", map[string]string{"release.openshift.io/create-only": "true"}, "v1alpha1")},
		liveCRDs:  []*apiextv1.CustomResourceDefinition{liveCRD("example.example.com", "v1beta2")},
	}, {
		name:      "delete manifest",
		manifests: []manifest.Manifest{crdManifest(t, "example.example.com", map[string]string{"release.openshift.io/delete": "true"}, "v1alpha1")},
		liveCRDs:  []*apiextv1.CustomResourceDefinition{liveCRD("example.example.com", "v1beta2")},
	}, {
		name: "multiple offenders aggregated",
		manifests: []manifest.Manifest{
			crdManifest(t, "first.example.com", nil, "v1alpha1"),
			crdManifest(t, "second.example.com", nil, "v1alpha1", "v1beta1"),
		},
		liveCRDs: []*apiextv1.CustomResourceDefinition{
			liveCRD("first.example.com", "v1beta2"),
			liveCRD("second.example.com", "v1beta1", "v1beta2"),
		},
		expectedError: `The target release does not list the following stored CustomResourceDefinition versions:
* CustomResourceDefinition first.example.com has stored versions [v1beta2], but the target release only includes spec.versions [v1alpha1]. Something other than the cluster-version operator has modified the CRD. Identify the writer and migrate or remove the stored versions [v1beta2] before updating.
* CustomResourceDefinition second.example.com has stored versions [v1beta2], but the target release only includes spec.versions [v1alpha1 v1beta1]. Something other than the cluster-version operator has modified the CRD. Identify the writer and migrate or remove the stored versions [v1beta2] before updating.`,
	}, {
		name:          "capability-enabled manifest",
		manifests:     []manifest.Manifest{crdManifest(t, "example.example.com", map[string]string{"capability.openshift.io/name": "baremetal"}, "v1alpha1")},
		liveCRDs:      []*apiextv1.CustomResourceDefinition{liveCRD("example.example.com", "v1beta2")},
		capabilities:  enabledBaremetal,
		expectedError: `CustomResourceDefinition example.example.com has stored versions [v1beta2], but the target release only includes spec.versions [v1alpha1]. Something other than the cluster-version operator has modified the CRD. Identify the writer and migrate or remove the stored versions [v1beta2] before updating.`,
	}}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			preconditions := New(newFakeCRDClient(test.liveCRDs...))
			err := preconditions.Run(context.Background(), precondition.ReleaseContext{
				Manifests:           test.manifests,
				Capabilities:        test.capabilities,
				Overrides:           test.overrides,
				EnabledFeatureGates: sets.New[string](),
			})

			if test.expectedError == "" {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if err.Error() != test.expectedError {
				t.Fatalf("expected error:\n%s\ngot:\n%s", test.expectedError, err.Error())
			}
			perr, ok := err.(*precondition.Error)
			if !ok {
				t.Fatalf("expected *precondition.Error, got %T", err)
			}
			if perr.Reason != "CRDStoredVersionsNotInRelease" {
				t.Errorf("unexpected reason %q", perr.Reason)
			}
			if perr.NonBlockingWarning {
				t.Error("expected a blocking error")
			}
		})
	}
}

func TestPreconditionForceIsWarning(t *testing.T) {
	err := New(newFakeCRDClient(liveCRD("example.example.com", "v1beta2"))).Run(context.Background(), precondition.ReleaseContext{
		Manifests:           []manifest.Manifest{crdManifest(t, "example.example.com", nil, "v1alpha1")},
		EnabledFeatureGates: sets.New[string](),
	})
	if err == nil {
		t.Fatal("expected an error, got nil")
	}

	block, summary := precondition.Summarize([]error{err}, true)
	if block {
		t.Error("expected force to turn the block into a warning")
	}
	if !strings.Contains(summary.Error(), "Forced through blocking failures") {
		t.Errorf("expected summary to describe the forced update, got %v", summary)
	}
}
