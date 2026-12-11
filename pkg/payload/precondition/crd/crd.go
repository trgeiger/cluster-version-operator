package crd

import (
	"context"
	"fmt"
	"strings"

	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextclientv1 "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/typed/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/openshift/cluster-version-operator/lib/resourceapply"
	"github.com/openshift/cluster-version-operator/lib/resourcedelete"
	"github.com/openshift/cluster-version-operator/pkg/payload/precondition"
)

const nonBlockingWarning = false

type Precondition struct {
	client apiextclientv1.CustomResourceDefinitionsGetter
}

func New(client apiextclientv1.CustomResourceDefinitionsGetter) *Precondition {
	return &Precondition{client: client}
}

func (p *Precondition) Name() string { return "CRDStoredVersions" }

func (p *Precondition) Run(ctx context.Context, releaseContext precondition.ReleaseContext) error {
	conflicts := []string{}
	for i := range releaseContext.Manifests {
		manifest := &releaseContext.Manifests[i]
		if manifest.GVK != apiextv1.SchemeGroupVersion.WithKind("CustomResourceDefinition") {
			continue
		}

		capabilities := releaseContext.Capabilities
		if err := manifest.Include(nil, nil, nil, &capabilities, releaseContext.Overrides, releaseContext.EnabledFeatureGates, nil); err != nil {
			continue
		}
		if resourceapply.IsCreateOnly(manifest.Obj) {
			continue
		}
		if deleteRequested, err := resourcedelete.ValidDeleteAnnotation(manifest.Obj.GetAnnotations()); err == nil && deleteRequested {
			continue
		}

		var desired apiextv1.CustomResourceDefinition
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(manifest.Obj.Object, &desired); err != nil {
			return &precondition.Error{
				Nested:  err,
				Reason:  "InvalidCRDManifest",
				Message: fmt.Sprintf("could not decode CustomResourceDefinition %s: %v", manifest, err),
				Name:    p.Name(),
			}
		}

		live, err := p.client.CustomResourceDefinitions().Get(ctx, desired.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return &precondition.Error{
				Nested:  err,
				Reason:  "UnknownError",
				Message: fmt.Sprintf("could not get CustomResourceDefinition %s: %v", desired.Name, err),
				Name:    p.Name(),
			}
		}

		desiredVersions := sets.New[string]()
		for _, version := range desired.Spec.Versions {
			desiredVersions.Insert(version.Name)
		}
		missing := sets.New(live.Status.StoredVersions...).Difference(desiredVersions)
		if missing.Len() == 0 {
			continue
		}

		conflicts = append(conflicts, conflictMessage(desired.Name, missing, desired.Spec.Versions))
	}
	if len(conflicts) == 0 {
		return nil
	}

	var message string
	if len(conflicts) == 1 {
		message = conflicts[0]
	} else {
		message = fmt.Sprintf("The target release does not list the following stored CustomResourceDefinition versions:\n* %s", strings.Join(conflicts, "\n* "))
	}

	return &precondition.Error{
		Reason:             "CRDStoredVersionsNotInRelease",
		Message:            message,
		Name:               p.Name(),
		NonBlockingWarning: nonBlockingWarning,
	}
}

func conflictMessage(name string, missing sets.Set[string], versions []apiextv1.CustomResourceDefinitionVersion) string {
	targetVersions := make([]string, 0, len(versions))
	for _, version := range versions {
		targetVersions = append(targetVersions, version.Name)
	}
	return fmt.Sprintf(
		"CustomResourceDefinition %s has stored versions %v, but the target release only includes spec.versions %v. Something other than the cluster-version operator has modified the CRD. Identify the writer and migrate or remove the stored versions %v before updating.",
		name,
		sets.List(missing),
		targetVersions,
		sets.List(missing),
	)
}
