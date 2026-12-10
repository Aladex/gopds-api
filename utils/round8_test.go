package utils

import (
	"context"
	"strings"
	"testing"
)

func TestMobiFromEPUBReturnsOnlyKindlegenCodesAndExit(t *testing.T) {
	lines := []string{
		"Error(prcgen):E21027: first book title",
		"Error(prcgen):E21027: repeated title",
		"Error(prcgen):E21017: second title",
		"Error(prcgen):E3: third",
		"Error(prcgen):E4: fourth",
		"Error(prcgen):E5: fifth",
		"Error(prcgen):E6: sixth",
		"Error(prcgen):E7: seventh",
		"Error(prcgen):E8: eighth",
		"Error(prcgen):E9: ninth",
		"Error(prcgen):E123456789: too many digits",
	}
	kg := fakeKindlegen(t, "printf '%s\\n' '"+strings.Join(lines, "' '")+"'\nexit 2")
	_, err := MobiFromEPUB(context.Background(), tinyEPUB(t), t.TempDir(), kg, 0)
	if err == nil {
		t.Fatal("conversion succeeded")
	}
	want := "kindlegen conversion failed: E21027,E21017,E3,E4,E5,E6,E7,E8 exit=2"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
	for _, leaked := range []string{"first book title", "repeated title", "second title", "ninth", "too many digits"} {
		if strings.Contains(err.Error(), leaked) {
			t.Errorf("error contains kindlegen/book text %q: %q", leaked, err)
		}
	}
}
