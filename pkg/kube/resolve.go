package kube

import (
	"bytes"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/resource"
)

// listChunk is kubectl's page size for list requests.
const listChunk = 500

// Filter selects objects by something other than their name.
type Filter struct {
	LabelSelector string
	AllNamespaces bool
}

// Resolve turns kubectl-style resource refs (e.g. "deploy/api") into *resource.Info
// objects. Fetched objects include managedFields (the builder does not strip them).
func Resolve(getter resource.RESTClientGetter, namespace string, filter Filter, args []string) ([]*resource.Info, error) {
	r := resource.NewBuilder(getter).
		Unstructured().
		NamespaceParam(namespace).DefaultNamespace().AllNamespaces(filter.AllNamespaces).
		LabelSelectorParam(filter.LabelSelector).
		RequestChunksOf(listChunk).
		ResourceTypeOrNameArgs(true, args...).
		ContinueOnError().
		Latest().
		Flatten().
		Do()
	if err := r.Err(); err != nil {
		return nil, err
	}
	return r.Infos()
}

// ManifestObject is one object of a manifest and its live counterpart.
type ManifestObject struct {
	Desired *unstructured.Unstructured
	Live    *resource.Info
}

// ResolveManifest reads every object in a multi-document manifest (List kinds
// included) and fetches its live counterpart. Objects without a namespace get
// the given one. Next to the pairs it found, it returns an error for each object
// that does not exist (missing), and one for the objects it could not read or fetch.
func ResolveManifest(getter resource.RESTClientGetter, namespace string, data []byte) (found []ManifestObject, missing []error, err error) {
	infos, err := resource.NewBuilder(getter).
		Unstructured().
		NamespaceParam(namespace).DefaultNamespace().
		Stream(bytes.NewReader(data), "desired manifest").
		ContinueOnError().
		Flatten().
		Do().
		Infos()
	if err == nil && len(infos) == 0 {
		return nil, nil, errors.New("desired manifest is empty")
	}
	errs := []error{hideDecodeErrors(err)}
	for _, info := range infos {
		desired, ok := info.Object.(*unstructured.Unstructured)
		if !ok {
			errs = append(errs, fmt.Errorf("unexpected object type %T for %s", info.Object, info.Name))
			continue
		}
		if !info.Namespaced() {
			desired.SetNamespace("") // the apiserver drops it too; kept, it would show as added
		}
		if err := info.Get(); err != nil { // replaces info.Object with the live object
			ref := desired.GetKind() + "/" + desired.GetName()
			if ns := desired.GetNamespace(); ns != "" {
				ref += " in " + ns
			}
			err = fmt.Errorf("%s: %w", ref, err)
			// A 404 without an API status (a proxy, say) does not mean the object is missing.
			if apierrors.IsNotFound(err) && !apierrors.IsUnexpectedServerError(err) {
				missing = append(missing, err)
			} else {
				errs = append(errs, err)
			}
			continue
		}
		found = append(found, ManifestObject{Desired: desired, Live: info})
	}
	return found, missing, errors.Join(errs...)
}
