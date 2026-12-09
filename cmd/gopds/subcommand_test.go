package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

// The parser runs from the same binary as the site but must never read the
// site's configuration: config.yaml carries the JWT secret and every
// credential. A config file that would make the site panic proves it.
func TestUploadParserSubcommandSkipsConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("app: [this is not a mapping\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	viper.Reset()

	code, handled := subcommand([]string{"gopds", "upload-parser", "health", "--addr", "127.0.0.1:1"})
	if !handled {
		t.Fatal("upload-parser was not dispatched as a subcommand")
	}
	if code != 1 {
		t.Fatalf("health against a closed port: exit %d, want 1", code)
	}
	if used := viper.ConfigFileUsed(); used != "" {
		t.Fatalf("subcommand loaded configuration from %s", used)
	}
}

func TestNoSubcommandFallsThroughToTheSite(t *testing.T) {
	for _, args := range [][]string{{"gopds"}, {"gopds", "--help"}, {"gopds", "serve"}} {
		if _, handled := subcommand(args); handled {
			t.Fatalf("%v was taken as a subcommand", args)
		}
	}
}
