package runtime

import (
	"context"
	"io"
	"reflect"
	"testing"
)

func TestNames(t *testing.T) {
	if NetworkName("my-app") != "hv-my-app" {
		t.Fatal("network name")
	}
	if NetworkAlias("my-app", "web") != "hv-my-app-web" {
		t.Fatal("network alias")
	}
	if ContainerName("my-app", "web", "12345678-aaaa-bbbb-cccc-ddddeeeeffff") != "hv-my-app-web-12345678" {
		t.Fatal("container name")
	}
}

func TestNormalizePublish(t *testing.T) {
	cases := map[string]string{
		"8080:80":           "127.0.0.1:8080:80",
		"8080:80/tcp":       "127.0.0.1:8080:80/tcp",
		"80":                "127.0.0.1::80",
		"127.0.0.1:8080:80": "127.0.0.1:8080:80",
		"0.0.0.0:8080:80":   "0.0.0.0:8080:80",
		"[::1]:8080:80":     "[::1]:8080:80",
	}
	for input, expected := range cases {
		if actual := NormalizePublish(input); actual != expected {
			t.Fatalf("%s => %s, want %s", input, actual, expected)
		}
	}
}

func TestBuildCreateArgs(t *testing.T) {
	cpus := 0.5
	pids := 512
	args, err := BuildCreateArgs(Container{
		Name:    "hv-my-app-web-12345678",
		Image:   "nginx:1.27-alpine",
		Network: "hv-my-app",
		Aliases: []string{"hv-my-app-web"},
		Labels: map[string]string{
			"hardvoxel.service": "web",
			"hardvoxel.project": "my-app",
		},
		Env:             map[string]string{"B": "2", "A": "1"},
		Volumes:         []string{"data:/data"},
		Ports:           []string{"127.0.0.1:8080:80"},
		CPUs:            &cpus,
		Memory:          "256m",
		SecurityOptions: []string{"no-new-privileges:true"},
		CapDrop:         []string{"ALL"},
		CapAdd:          []string{"SETUID", "CHOWN"},
		PIDsLimit:       &pids,
		ReadOnly:        true,
		Mounts:          []Mount{{Source: "/tmp/secret", Target: "/run/secrets/db"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	expected := []string{
		"create", "--name", "hv-my-app-web-12345678",
		"--label", "hardvoxel.project=my-app",
		"--label", "hardvoxel.service=web",
		"--network", "hv-my-app",
		"--network-alias", "hv-my-app-web",
		"--restart", "unless-stopped",
		"--security-opt", "no-new-privileges:true",
		"--cap-drop", "ALL",
		"--cap-add", "CHOWN",
		"--cap-add", "SETUID",
		"--pids-limit", "512",
		"--read-only",
		"--env", "A=1",
		"--env", "B=2",
		"--volume", "data:/data",
		"--publish", "127.0.0.1:8080:80",
		"--cpus", "0.5",
		"--memory", "256m",
		"--volume", "/tmp/secret:/run/secrets/db:ro,Z",
		"nginx:1.27-alpine",
	}
	if !reflect.DeepEqual(args, expected) {
		t.Fatalf("args = %#v", args)
	}
}

type fakeRunner struct {
	args   []string
	stdout string
	stderr string
	err    error
}

func (f *fakeRunner) Run(ctx context.Context, name string, args []string, stdout, stderr io.Writer) error {
	f.args = append([]string{name}, args...)
	if f.stdout != "" && stdout != nil {
		_, _ = io.WriteString(stdout, f.stdout)
	}
	if f.stderr != "" && stderr != nil {
		_, _ = io.WriteString(stderr, f.stderr)
	}
	return f.err
}

func TestBuildCreateArgsRejectsInvalidPIDsLimit(t *testing.T) {
	pids := 0
	if _, err := BuildCreateArgs(Container{Name: "hv-test", Image: "nginx", Network: "hv-test", PIDsLimit: &pids}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestCLIUsesInjectedRunner(t *testing.T) {
	runner := &fakeRunner{stdout: "container-id\n"}
	client := &CLI{Command: "docker", Runner: runner}
	id, err := client.Create(context.Background(), Container{
		Name: "hv-test", Image: "nginx", Network: "hv-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != "container-id" {
		t.Fatalf("id = %q", id)
	}
	if runner.args[0] != "docker" || runner.args[1] != "create" || runner.args[2] != "--name" {
		t.Fatalf("args = %#v", runner.args)
	}
}

func TestImageRepository(t *testing.T) {
	tests := map[string]string{
		"nginx":                             "docker.io/library/nginx",
		"nginx:1.27-alpine":                 "docker.io/library/nginx",
		"library/nginx:1.27":                "docker.io/library/nginx",
		"docker.io/nginx:1.27":              "docker.io/library/nginx",
		"index.docker.io/library/nginx:1":   "docker.io/library/nginx",
		"user/app:1":                        "docker.io/user/app",
		"ghcr.io/user/app:1":                "ghcr.io/user/app",
		"127.0.0.1:5000/user/app:1":         "127.0.0.1:5000/user/app",
		"localhost:5000/user/app@sha256:aa": "localhost:5000/user/app",
	}
	for input, expected := range tests {
		if got := imageRepository(input); got != expected {
			t.Errorf("imageRepository(%q) = %q, want %q", input, got, expected)
		}
	}
}

func TestSelectRepoDigest(t *testing.T) {
	digests := []string{
		"127.0.0.1:5000/mirror/nginx@sha256:aaaa",
		"docker.io/library/nginx@sha256:bbbb",
	}
	got := selectRepoDigest("nginx:1.27-alpine", digests)
	if got != "docker.io/library/nginx@sha256:bbbb" {
		t.Fatalf("digest = %q", got)
	}
	if got := selectRepoDigest("busybox:1.36", digests); got != "" {
		t.Fatalf("unexpected digest = %q", got)
	}
}

func TestImageDigestUsesMatchingRepository(t *testing.T) {
	runner := &fakeRunner{stdout: `[{
		"Id": "sha256:local",
		"RepoDigests": [
			"127.0.0.1:5000/mirror/nginx@sha256:aaaa",
			"docker.io/library/nginx@sha256:bbbb"
		]
	}]`}
	client := &CLI{Command: "docker", Runner: runner}
	digest, err := client.ImageDigest(context.Background(), "nginx:1.27-alpine")
	if err != nil {
		t.Fatal(err)
	}
	if digest != "docker.io/library/nginx@sha256:bbbb" {
		t.Fatalf("digest = %q", digest)
	}
}
