package controller

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"

	idpv1alpha1 "github.com/JIUNG9/idp-operator/api/v1alpha1"
)

// Every manifest in examples/ is something a reader applies as is. Strict
// decoding refuses an unknown or wrongly cased field, which a plain unmarshal
// would accept or drop, and Validate applies the controller's own rules.
func TestExamplesDecodeAndValidate(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := idpv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	decoder := serializer.NewCodecFactory(scheme, serializer.EnableStrict).UniversalDeserializer()

	files, err := filepath.Glob("../../examples/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no examples found")
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			// The decoder reads one document; a second one would go unchecked.
			if bytes.Contains(raw, []byte("\n---")) {
				t.Fatal("holds more than one YAML document; decode each of them here")
			}
			obj, _, err := decoder.Decode(raw, nil, nil)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			sd, ok := obj.(*idpv1alpha1.ServiceDeployment)
			if !ok {
				t.Fatalf("decoded a %T, want a ServiceDeployment", obj)
			}
			if err := Validate(sd); err != nil {
				t.Errorf("Validate: %v", err)
			}
		})
	}
}
