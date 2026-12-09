package uploadgate

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

func TestReadFB2ZipRules(t *testing.T) {
	valid := []byte(`<FictionBook/>`)
	tests := []struct {
		name   string
		files  map[string]string
		mutate func([]byte) []byte
		limit  int64
		accept bool
	}{
		{name: "two FB2", files: map[string]string{"a.fb2": string(valid), "b.FB2": string(valid)}},
		{name: "extra file", files: map[string]string{"a.fb2": string(valid), "readme.txt": "no"}},
		{name: "traversal", files: map[string]string{"../a.fb2": string(valid)}},
		{name: "backslash", files: map[string]string{`dir\a.fb2`: string(valid)}},
		{name: "Windows drive", files: map[string]string{`C:/a.fb2`: string(valid)}},
		{name: "subfolder", files: map[string]string{"dir/a.fb2": string(valid)}, accept: true},
		{name: "directory allowed", files: map[string]string{"dir/": "", "dir/a.fb2": string(valid)}, accept: true},
		{name: "actual inflated size", files: map[string]string{"a.fb2": strings.Repeat("x", 4096)}, limit: 1024},
		{name: "claimed giant size", files: map[string]string{"a.fb2": string(valid)}, mutate: func(b []byte) []byte {
			i := bytes.LastIndex(b, []byte{'P', 'K', 1, 2})
			if i < 0 {
				return b
			}
			binary.LittleEndian.PutUint32(b[i+24:i+28], 1<<30)
			return b
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			data := makeZip(t, tc.files)
			if tc.mutate != nil {
				data = tc.mutate(data)
			}
			lim := ZipLimits{MaxEntries: 16, MaxFB2Bytes: 1 << 20}
			if tc.limit > 0 {
				lim.MaxFB2Bytes = tc.limit
			}
			got, err := ReadFB2Zip(bytes.NewReader(data), int64(len(data)), lim)
			if tc.accept {
				if err != nil {
					t.Fatalf("ReadFB2Zip: %v", err)
				}
				if !bytes.Equal(got, valid) {
					t.Fatalf("got %q", got)
				}
			} else if err == nil {
				t.Fatal("archive accepted")
			}
		})
	}
}

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
