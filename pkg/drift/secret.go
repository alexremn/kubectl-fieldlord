package drift

import (
	"errors"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func isSecret(u *unstructured.Unstructured) bool { return u.GetKind() == "Secret" }

// HideSecretValue removes the value that a schema error about a Secret quotes
// ("...: expected string, got <value>"), whether structured-merge-diff or the
// apiserver wrote it. Later errors in the same message go too: a value can hold
// any text, so its end cannot be found.
func HideSecretValue(obj *unstructured.Unstructured, err error) error {
	if err == nil || !isSecret(obj) {
		return err
	}
	if msg, _, found := strings.Cut(err.Error(), ", got "); found {
		return errors.New(msg + " (value hidden)")
	}
	return err
}
