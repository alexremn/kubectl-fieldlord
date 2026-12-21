package kube

import (
	"errors"
	"regexp"
	"strings"

	utilerrors "k8s.io/apimachinery/pkg/util/errors"
)

var decodePosition = regexp.MustCompile(`yaml: (line \d+):|json: (offset \d+):`)

// DecodeError replaces a parser's error about a manifest. Parsers quote what they
// could not read, up to the whole object when it has no kind, and that can be
// Secret data. Only the position is kept.
func DecodeError(err error) error {
	if strings.Contains(err.Error(), "Object 'Kind' is missing") {
		return errors.New("an object has no valid apiVersion and kind")
	}
	msg := "not a valid Kubernetes object in YAML or JSON"
	if m := decodePosition.FindStringSubmatch(err.Error()); m != nil {
		msg += " (" + m[1] + m[2] + ")"
	}
	return errors.New(msg + "; the parser's message is hidden because it can quote Secret data")
}

// hideDecodeErrors applies DecodeError to the resource builder's parse errors. The
// builder keeps only their text, so its own prefixes are what identifies them.
func hideDecodeErrors(err error) error {
	var agg utilerrors.Aggregate
	if errors.As(err, &agg) {
		errs := make([]error, 0, len(agg.Errors()))
		for _, e := range agg.Errors() {
			errs = append(errs, hideDecodeErrors(e))
		}
		return errors.Join(errs...)
	}
	if err != nil && (strings.HasPrefix(err.Error(), "unable to decode ") || strings.HasPrefix(err.Error(), "error parsing ")) {
		return errors.New("decoding desired manifest: " + DecodeError(err).Error())
	}
	return err
}
