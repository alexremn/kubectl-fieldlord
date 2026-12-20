package cmd

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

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
			return nil, nil, fmt.Errorf("reading desired manifest: %w", rerr)
		}
		var m map[string]any
		if uerr := yaml.Unmarshal(d, &m); uerr != nil {
			return nil, nil, fmt.Errorf("decoding desired manifest: %w", uerr)
		}
		if m == nil {
			continue
		}
		if obj != nil {
			return nil, nil, errors.New("desired manifest holds more than one object; pass exactly one")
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
	ref := live.GetKind() + "/" + live.GetName()
	switch {
	case desired.GetAPIVersion() != "" && desired.GroupVersionKind().Group != live.GroupVersionKind().Group:
		return fmt.Errorf("desired manifest is in API group %q, but %s is in %q", desired.GroupVersionKind().Group, ref, live.GroupVersionKind().Group)
	case desired.GetKind() != "" && desired.GetKind() != live.GetKind():
		return fmt.Errorf("desired manifest is a %s, but %s is a %s", desired.GetKind(), ref, live.GetKind())
	case desired.GetName() != "" && desired.GetName() != live.GetName():
		return fmt.Errorf("desired manifest names %q, not %s", desired.GetName(), ref)
	case live.GetNamespace() != "" && desired.GetNamespace() != "" && desired.GetNamespace() != live.GetNamespace():
		return fmt.Errorf("desired manifest is in namespace %q, but %s is in %q", desired.GetNamespace(), ref, live.GetNamespace())
	}
	return nil
}
