package uploadgate

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDocumentIDLimitRefusesGeneratedIdentity(t *testing.T) {
	opt := testOptions()
	opt.NewID = nil
	opt.Limits.Meta.MaxIDBytes = 8
	got, err := Canonicalize(context.Background(), []byte(gateFB2("Title", `<p>Safe text.</p>`, "", nil)), opt)
	if got != nil {
		t.Fatal("an over-limit identity produced an artifact")
	}
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("error = %v, want ErrTooLarge", err)
	}
}

func TestFinalValidationDocumentIDLimit(t *testing.T) {
	canonical, err := Canonicalize(context.Background(), []byte(gateFB2("Title", `<p>Safe text.</p>`, "", nil)), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	overLimit := strings.Repeat("x", DefaultLimits().Meta.MaxIDBytes+1)
	mutated := bytes.Replace(canonical.FB2, []byte("<id>fixed-document-id</id>"), []byte("<id>"+overLimit+"</id>"), 1)
	if len(mutated) == len(canonical.FB2) {
		t.Fatal("fixture did not change the document ID")
	}
	if err := checkWritten(context.Background(), mutated, DefaultLimits()); err == nil {
		t.Fatal("serialized document-info ID exceeds MaxIDBytes but final validation accepted it")
	}
}
