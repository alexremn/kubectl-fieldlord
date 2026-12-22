package cmd

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/cli-runtime/pkg/resource"

	"github.com/alexremn/kubectl-fieldlord/pkg/kube"
	"github.com/alexremn/kubectl-fieldlord/pkg/render"
)

// manifestTarget is one object to compare with its desired state.
type manifestTarget struct {
	info    *resource.Info
	live    *unstructured.Unstructured
	desired *unstructured.Unstructured
	doc     []byte // desired as sent to the apiserver
}

// manifestTargets returns the objects command has to check: the named resource, or
// every object in the manifest. Targets can come with an error for the others.
func (o *cmdOptions) manifestTargets(command string, data []byte, errOut io.Writer) ([]manifestTarget, error) {
	if !o.fromManifest {
		t, err := o.namedTarget(command, data)
		if err != nil {
			return nil, err
		}
		return []manifestTarget{t}, nil
	}
	objs, missing, err := o.resolveManifest(o.configFlags, o.namespace, data)
	errs := []error{err}
	if o.allowMissing && len(objs) > 0 {
		o.skippedMissing = len(missing) > 0
		for _, m := range missing {
			fmt.Fprintf(errOut, "warning: %s; not checked\n", render.Printable(m.Error()))
		}
	} else {
		// Without the flag, or with no object found at all: that is more likely a
		// wrong namespace or cluster than a manifest of only new objects.
		errs = append(errs, missing...)
	}
	targets := make([]manifestTarget, 0, len(objs))
	for _, obj := range objs {
		live, ok := obj.Live.Object.(*unstructured.Unstructured)
		if !ok {
			errs = append(errs, fmt.Errorf("unexpected object type %T for %s", obj.Live.Object, obj.Live.Name))
			continue
		}
		doc, err := obj.Desired.MarshalJSON()
		if err != nil {
			errs = append(errs, fmt.Errorf("encoding %s: %w", o.ref(obj.Desired), err))
			continue
		}
		targets = append(targets, manifestTarget{info: obj.Live, live: live, desired: obj.Desired, doc: doc})
	}
	return targets, errors.Join(errs...)
}

// namedTarget pairs the one resource given as an argument with the one object in
// the manifest.
func (o *cmdOptions) namedTarget(command string, data []byte) (manifestTarget, error) {
	infos, err := o.resolve(o.configFlags, o.namespace, o.args)
	if err != nil {
		return manifestTarget{}, err
	}
	if len(infos) != 1 {
		return manifestTarget{}, fmt.Errorf("%s requires exactly one resource, got %d", command, len(infos))
	}
	live, ok := infos[0].Object.(*unstructured.Unstructured)
	if !ok {
		return manifestTarget{}, fmt.Errorf("unexpected object type %T for %s", infos[0].Object, infos[0].Name)
	}
	doc, m, err := singleDocument(data)
	if err != nil {
		return manifestTarget{}, err
	}
	desired := &unstructured.Unstructured{Object: m}
	if err := checkSameObject(desired, live); err != nil {
		return manifestTarget{}, err
	}
	return manifestTarget{info: infos[0], live: live, desired: desired, doc: doc}, nil
}

// singleDocument returns the one object in a desired manifest, as its own
// document bytes and decoded. Empty and comment-only documents are skipped; a
// second object is an error, because only the first would be checked.
func singleDocument(data []byte) (doc []byte, obj map[string]any, err error) {
	r := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
	for {
		d, rerr := r.Read()
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, nil, fmt.Errorf("reading desired manifest: %w", kube.DecodeError(rerr))
		}
		var m map[string]any
		if uerr := utilyaml.Unmarshal(d, &m); uerr != nil {
			return nil, nil, fmt.Errorf("decoding desired manifest: %w", kube.DecodeError(uerr))
		}
		if m == nil {
			continue
		}
		if obj != nil {
			return nil, nil, errors.New("desired manifest holds more than one object; pass exactly one, or leave out the resource argument to check them all")
		}
		doc, obj = d, m
	}
	if obj == nil {
		return nil, nil, errors.New("desired manifest is empty")
	}
	return doc, obj, nil
}

// checkSameObject rejects a manifest that describes a different object than
// live. Identity fields the manifest leaves out are not checked.
func checkSameObject(desired, live *unstructured.Unstructured) error {
	ref := render.Printable(live.GetKind() + "/" + live.GetName())
	switch {
	case desired.GetAPIVersion() != "" && desired.GroupVersionKind().Group != live.GroupVersionKind().Group:
		return fmt.Errorf("desired manifest is in API group %q, but %s is in %q", desired.GroupVersionKind().Group, ref, live.GroupVersionKind().Group)
	case desired.GetKind() != "" && desired.GetKind() != live.GetKind():
		return fmt.Errorf("desired manifest is a %s, but %s is a %s", desired.GetKind(), ref, live.GetKind())
	case desired.GetAPIVersion() != "" && desired.GetAPIVersion() != live.GetAPIVersion():
		return fmt.Errorf("desired manifest is in %s, but %s was read as %s; leave out the resource to read it in the manifest's version", desired.GetAPIVersion(), ref, live.GetAPIVersion())
	case desired.GetName() != "" && desired.GetName() != live.GetName():
		return fmt.Errorf("desired manifest names %q, not %s", desired.GetName(), ref)
	case live.GetNamespace() != "" && desired.GetNamespace() != "" && desired.GetNamespace() != live.GetNamespace():
		return fmt.Errorf("desired manifest is in namespace %q, but %s is in %q", desired.GetNamespace(), ref, live.GetNamespace())
	}
	return nil
}
