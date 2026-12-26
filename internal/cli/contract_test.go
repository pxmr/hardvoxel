package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/pxmr/hardvoxel/internal/version"
)

func TestCoreCLIHelpContract(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := RunWith(context.Background(), []string{"help"}, &out, &errOut, Dependencies{}); err != nil {
		t.Fatal(err)
	}
	help := out.String()
	for _, command := range []string{
		"hardvoxel login", "hardvoxel init", "hardvoxel up", "hardvoxel status",
		"hardvoxel deployments", "hardvoxel logs", "hardvoxel down", "hardvoxel stop",
		"hardvoxel rollback", "hardvoxel server", "hardvoxel admin token",
		"hardvoxel admin audit", "hardvoxel admin volume", "hardvoxel secret",
		"hardvoxel backup", "hardvoxel restore", "hardvoxel help", "hardvoxel version",
	} {
		if !strings.Contains(help, command) {
			t.Fatalf("help is missing %q; update the CLI contract test and docs for any command change", command)
		}
	}
	for _, removed := range []string{"hardvoxel preview", "hardvoxel access-logs", "hardvoxel metrics"} {
		if strings.Contains(help, removed) {
			t.Fatalf("help advertises removed command %q", removed)
		}
	}
}

func TestCLIAndDaemonVersionContract(t *testing.T) {
	if version.Version == "" {
		t.Fatal("version.Version is empty")
	}
	for _, args := range [][]string{{"version"}, {"--version"}} {
		var out, errOut bytes.Buffer
		if err := RunWith(context.Background(), args, &out, &errOut, Dependencies{}); err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(out.String()) != version.Version {
			t.Fatalf("%v output = %q, want %q", args, out.String(), version.Version)
		}
	}
}
