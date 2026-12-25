package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParsePublish(t *testing.T) {
	cases := []struct {
		input                            string
		hostIP, hostPort, port, protocol string
	}{
		{"8080:80", "127.0.0.1", "8080", "80", "tcp"},
		{"127.0.0.1::80", "127.0.0.1", "", "80", "tcp"},
		{"[::1]:8080:53/udp", "::1", "8080", "53", "udp"},
		{"0.0.0.0:9000:90", "0.0.0.0", "9000", "90", "tcp"},
	}
	for _, tc := range cases {
		hostIP, hostPort, port, protocol, err := parsePublish(tc.input)
		if err != nil {
			t.Fatalf("parsePublish(%q) error = %v", tc.input, err)
		}
		if hostIP != tc.hostIP || hostPort != tc.hostPort || port != tc.port || protocol != tc.protocol {
			t.Fatalf("parsePublish(%q) = %q/%q/%q/%q", tc.input, hostIP, hostPort, port, protocol)
		}
	}
	for _, input := range []string{"", "bad", "8080:", "8080:0", "8080:70000", "127.0.0.1:8080:80/sctp"} {
		if _, _, _, _, err := parsePublish(input); err == nil {
			t.Fatalf("parsePublish(%q) should fail", input)
		}
	}
}

func TestParseMemoryBytes(t *testing.T) {
	cases := map[string]int64{
		"256m": 256 * 1024 * 1024,
		"1g":   1024 * 1024 * 1024,
		"1.5g": int64(1.5 * 1024 * 1024 * 1024),
		"64k":  64 * 1024,
		"1024": 1024,
		"2M":   2 * 1024 * 1024,
	}
	for input, expected := range cases {
		value, err := parseMemoryBytes(input)
		if err != nil || value != expected {
			t.Fatalf("parseMemoryBytes(%q) = %d, %v; want %d", input, value, err, expected)
		}
	}
	for _, input := range []string{"", "0", "-1m", "bad", "1t"} {
		if input == "" {
			if value, err := parseMemoryBytes(input); err != nil || value != 0 {
				t.Fatalf("parseMemoryBytes(\"\") = %d, %v", value, err)
			}
			continue
		}
		if _, err := parseMemoryBytes(input); err == nil {
			t.Fatalf("parseMemoryBytes(%q) should fail", input)
		}
	}
}

func TestBuildEngineCreateRequest(t *testing.T) {
	cpus := 0.5
	pids := 512
	request, err := buildEngineCreateRequest(Container{
		Name:            "hv-my-app-web-12345678",
		Image:           "nginx:1.27-alpine",
		Network:         "hv-my-app",
		Aliases:         []string{"hv-my-app-web"},
		Labels:          map[string]string{"hardvoxel.project": "my-app"},
		Env:             map[string]string{"B": "2", "A": "1"},
		Volumes:         []string{"data:/data", "./local:/local:ro"},
		Ports:           []string{"8080:80", "127.0.0.1::80", "[::1]:5353:53/udp"},
		Restart:         "unless-stopped",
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
	if request.Image != "nginx:1.27-alpine" || !reflect.DeepEqual(request.Env, []string{"A=1", "B=2"}) {
		t.Fatalf("request = %#v", request)
	}
	if request.NetworkingConfig == nil || !reflect.DeepEqual(request.NetworkingConfig.EndpointsConfig["hv-my-app"].Aliases, []string{"hv-my-app-web"}) {
		t.Fatalf("networking = %#v", request.NetworkingConfig)
	}
	host := request.HostConfig
	if host.NetworkMode != "hv-my-app" || host.RestartPolicy == nil || host.RestartPolicy.Name != "unless-stopped" {
		t.Fatalf("host config = %#v", host)
	}
	if !reflect.DeepEqual(host.SecurityOpt, []string{"no-new-privileges:true"}) ||
		!reflect.DeepEqual(host.CapDrop, []string{"ALL"}) ||
		!reflect.DeepEqual(host.CapAdd, []string{"CHOWN", "SETUID"}) ||
		host.PIDsLimit == nil || *host.PIDsLimit != 512 || !host.ReadonlyRootfs {
		t.Fatalf("isolation = %#v", host)
	}
	if host.NanoCPUs != 500_000_000 || host.Memory != 256*1024*1024 {
		t.Fatalf("resources = %#v", host)
	}
	if len(host.Binds) != 3 || host.Binds[0] != "data:/data" || !strings.HasPrefix(host.Binds[1], "/") ||
		!strings.HasSuffix(host.Binds[1], "/local:ro") || host.Binds[2] != "/tmp/secret:/run/secrets/db:ro,Z" {
		t.Fatalf("binds = %#v", host.Binds)
	}
	if len(host.PortBindings["80/tcp"]) != 2 ||
		host.PortBindings["80/tcp"][0] != (PortBinding{HostIP: "127.0.0.1", HostPort: "8080"}) ||
		host.PortBindings["80/tcp"][1] != (PortBinding{HostIP: "127.0.0.1", HostPort: ""}) ||
		len(host.PortBindings["53/udp"]) != 1 ||
		host.PortBindings["53/udp"][0] != (PortBinding{HostIP: "::1", HostPort: "5353"}) {
		t.Fatalf("port bindings = %#v", host.PortBindings)
	}
	if _, ok := request.ExposedPorts["80/tcp"]; !ok {
		t.Fatalf("exposed ports = %#v", request.ExposedPorts)
	}
	if _, ok := request.ExposedPorts["53/udp"]; !ok {
		t.Fatalf("exposed ports = %#v", request.ExposedPorts)
	}
}

func TestEnginePull(t *testing.T) {
	var gotFromImage string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/images/create" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		gotFromImage = r.URL.Query().Get("fromImage")
		_, _ = io.WriteString(w, "{\"status\":\"Pulling from library/nginx\"}\n{\"status\":\"Status: Image is up to date\"}\n")
	}))
	defer server.Close()
	engine, err := NewEngine(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Pull(context.Background(), "nginx:1.27-alpine"); err != nil {
		t.Fatal(err)
	}
	if gotFromImage != "nginx:1.27-alpine" {
		t.Fatalf("fromImage = %q", gotFromImage)
	}

	errorServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "{\"errorDetail\":{\"message\":\"unauthorized: authentication required\"},\"error\":\"unauthorized: authentication required\"}\n")
	}))
	defer errorServer.Close()
	engine, _ = NewEngine(errorServer.URL)
	if err := engine.Pull(context.Background(), "private/app"); !IsCode(err, "auth") {
		t.Fatalf("stream error = %v", err)
	}

	statusServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"No such image"}`)
	}))
	defer statusServer.Close()
	engine, _ = NewEngine(statusServer.URL)
	if err := engine.Pull(context.Background(), "missing:tag"); !IsCode(err, "not_found") {
		t.Fatalf("status error = %v", err)
	}
}

func TestEngineNetworkAndLifecycle(t *testing.T) {
	var networkExists, networkCreated, started, stopped, removed atomic.Bool
	var stopTimeout string
	var filterQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/networks/hv-my-app":
			if !networkExists.Load() {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"network not found"}`)
				return
			}
			_, _ = io.WriteString(w, `{"Name":"hv-my-app"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/networks/create":
			var payload struct {
				Name   string            `json:"Name"`
				Labels map[string]string `json:"Labels"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			if payload.Name != "hv-my-app" || payload.Labels["hardvoxel.project"] != "my-app" {
				t.Fatalf("network payload = %#v", payload)
			}
			networkExists.Store(true)
			networkCreated.Store(true)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"Id":"net-1"}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/networks/hv-my-app":
			networkExists.Store(false)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/containers/create":
			if r.URL.Query().Get("name") != "hv-my-app-web-1" {
				t.Fatalf("container name = %q", r.URL.Query().Get("name"))
			}
			var payload engineCreateRequest
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			if payload.Image != "nginx:1.27-alpine" || payload.HostConfig.NetworkMode != "hv-my-app" {
				t.Fatalf("create payload = %#v", payload)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"Id":"cid","Warnings":[]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/containers/cid/start":
			started.Store(true)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/containers/cid/stop":
			stopTimeout = r.URL.Query().Get("t")
			stopped.Store(true)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.Path == "/containers/cid":
			if r.URL.Query().Get("force") != "1" {
				t.Fatalf("force = %q", r.URL.Query().Get("force"))
			}
			removed.Store(true)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/containers/cid/json":
			_, _ = io.WriteString(w, `{
			  "Id":"cid","Name":"/hv-my-app-web-1",
			  "Config":{"Labels":{"hardvoxel.service":"web"}},
			  "State":{"Running":true},
			  "NetworkSettings":{"Networks":{"hv-my-app":{"IPAddress":"10.0.0.2"}},"Ports":{"80/tcp":[{"HostIp":"127.0.0.1","HostPort":"18080"}]}}
			}`)
		case r.Method == http.MethodGet && r.URL.Path == "/containers/json":
			filterQuery = r.URL.Query().Get("filters")
			if r.URL.Query().Get("all") != "1" {
				t.Fatalf("all = %q", r.URL.Query().Get("all"))
			}
			_, _ = io.WriteString(w, `[{"Id":"cid"}]`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/json") && strings.HasPrefix(r.URL.Path, "/images/"):
			_, _ = io.WriteString(w, `{"Id":"sha256:image","RepoDigests":["other.io/app@sha256:bad","nginx@sha256:good"]}`)
		default:
			t.Fatalf("unexpected request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
	}))
	defer server.Close()
	engine, err := NewEngine(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := engine.EnsureNetwork(ctx, "my-app"); err != nil {
		t.Fatal(err)
	}
	if err := engine.EnsureNetwork(ctx, "my-app"); err != nil || !networkCreated.Load() {
		t.Fatalf("ensure network err = %v", err)
	}
	id, err := engine.Create(ctx, Container{Name: "hv-my-app-web-1", Image: "nginx:1.27-alpine", Network: "hv-my-app"})
	if err != nil || id != "cid" {
		t.Fatalf("create = %q, %v", id, err)
	}
	if err := engine.Start(ctx, id); err != nil || !started.Load() {
		t.Fatalf("start err = %v", err)
	}
	if err := engine.Stop(ctx, id, 7); err != nil || !stopped.Load() || stopTimeout != "7" {
		t.Fatalf("stop err = %v, timeout = %q", err, stopTimeout)
	}
	if err := engine.Remove(ctx, id); err != nil || !removed.Load() {
		t.Fatalf("remove err = %v", err)
	}
	info, err := engine.Inspect(ctx, id)
	if err != nil || info.ID != "cid" || !info.Running() {
		t.Fatalf("inspect = %#v, %v", info, err)
	}
	if port := info.NetworkSettings.Ports["80/tcp"][0].HostPort; port != "18080" {
		t.Fatalf("port = %q", port)
	}
	containers, err := engine.ListContainers(ctx, "my-app")
	if err != nil || len(containers) != 1 || containers[0].ID != "cid" {
		t.Fatalf("list = %#v, %v", containers, err)
	}
	var filters map[string][]string
	if err := json.Unmarshal([]byte(filterQuery), &filters); err != nil || filters["label"][0] != "hardvoxel.project=my-app" {
		t.Fatalf("filters = %q, err = %v", filterQuery, err)
	}
	digest, err := engine.ImageDigest(ctx, "nginx:1.27-alpine")
	if err != nil || digest != "nginx@sha256:good" {
		t.Fatalf("digest = %q, %v", digest, err)
	}
	if err := engine.RemoveNetwork(ctx, "my-app"); err != nil {
		t.Fatal(err)
	}
}

func TestEngineErrorCodesAndResponseHandling(t *testing.T) {
	cases := []struct {
		status int
		body   string
		code   string
	}{
		{http.StatusNotFound, `{"message":"No such container"}`, "not_found"},
		{http.StatusConflict, `{"message":"container name already in use"}`, "conflict"},
		{http.StatusUnauthorized, `{"message":"unauthorized"}`, "auth"},
		{http.StatusInternalServerError, `{"message":"daemon exploded"}`, "failed"},
	}
	for _, tc := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		engine, err := NewEngine(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		_, err = engine.Inspect(context.Background(), "missing")
		server.Close()
		if !IsCode(err, tc.code) || !strings.Contains(err.Error(), "engine GET") {
			t.Fatalf("status %d error = %v, want code %s", tc.status, err, tc.code)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"No such container"}`)
	}))
	defer server.Close()
	engine, _ := NewEngine(server.URL)
	if err := engine.Stop(context.Background(), "missing", 1); err != nil {
		t.Fatalf("stop not_found should be ignored: %v", err)
	}
	if err := engine.Remove(context.Background(), "missing"); err != nil {
		t.Fatalf("remove not_found should be ignored: %v", err)
	}
	if err := engine.RemoveNetwork(context.Background(), "missing"); err != nil {
		t.Fatalf("network not_found should be ignored: %v", err)
	}

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, `{"Id":"late"}`)
	}))
	defer slow.Close()
	engine, _ = NewEngine(slow.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := engine.Inspect(ctx, "late"); !IsCode(err, "timeout") {
		t.Fatalf("timeout error = %v", err)
	}
}

func writeLogFrame(w io.Writer, stream byte, text string) {
	header := make([]byte, 8)
	header[0] = stream
	binary.BigEndian.PutUint32(header[4:], uint32(len(text)))
	_, _ = w.Write(header)
	_, _ = io.WriteString(w, text)
}

func readLogStream(t *testing.T, stream *LogStream) (string, string) {
	t.Helper()
	stdoutCh := make(chan string, 1)
	stderrCh := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(stream.Stdout)
		stdoutCh <- string(data)
	}()
	go func() {
		data, _ := io.ReadAll(stream.Stderr)
		stderrCh <- string(data)
	}()
	waitErr := stream.Wait()
	stdout := <-stdoutCh
	stderr := <-stderrCh
	if waitErr != nil {
		t.Fatalf("log wait error = %v", waitErr)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("log close error = %v", err)
	}
	return stdout, stderr
}

func TestEngineLogsMultiplexedAndRaw(t *testing.T) {
	var sawFollow, sawTail, sawStdout, sawStderr string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/containers/cid/logs" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		sawFollow = r.URL.Query().Get("follow")
		sawTail = r.URL.Query().Get("tail")
		sawStdout = r.URL.Query().Get("stdout")
		sawStderr = r.URL.Query().Get("stderr")
		w.Header().Set("content-type", "application/vnd.docker.multiplexed-stream")
		writeLogFrame(w, 1, "hello\n")
		writeLogFrame(w, 2, "oops\n")
		writeLogFrame(w, 1, "again\n")
	}))
	defer server.Close()
	engine, _ := NewEngine(server.URL)
	stream, err := engine.Logs(context.Background(), "cid", true, 5)
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr := readLogStream(t, stream)
	if stdout != "hello\nagain\n" || stderr != "oops\n" {
		t.Fatalf("stdout = %q, stderr = %q", stdout, stderr)
	}
	if sawFollow != "1" || sawTail != "5" || sawStdout != "1" || sawStderr != "1" {
		t.Fatalf("log query = follow=%q tail=%q stdout=%q stderr=%q", sawFollow, sawTail, sawStdout, sawStderr)
	}

	rawServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "plain log line\n")
	}))
	defer rawServer.Close()
	engine, _ = NewEngine(rawServer.URL)
	rawStream, err := engine.Logs(context.Background(), "cid", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	rawOut, rawErr := readLogStream(t, rawStream)
	if rawOut != "plain log line\n" || rawErr != "" {
		t.Fatalf("raw stdout = %q, stderr = %q", rawOut, rawErr)
	}

	errorServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"No such container"}`)
	}))
	defer errorServer.Close()
	engine, _ = NewEngine(errorServer.URL)
	if _, err := engine.Logs(context.Background(), "cid", false, 10); !IsCode(err, "not_found") {
		t.Fatalf("logs error = %v", err)
	}
}

func TestEngineContainerStats(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/containers/json":
			_, _ = io.WriteString(w, `[{"Id":"cid"}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/containers/cid/json":
			_, _ = io.WriteString(w, `{"Id":"cid","Name":"/hv-my-app-web-1","Config":{"Labels":{"hardvoxel.service":"web"}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/containers/cid/stats":
			if r.URL.Query().Get("stream") != "0" {
				t.Fatalf("stream = %q", r.URL.Query().Get("stream"))
			}
			_, _ = io.WriteString(w, `{
			  "cpu_stats":{"cpu_usage":{"total_usage":200},"system_cpu_usage":1000,"online_cpus":2},
			  "precpu_stats":{"cpu_usage":{"total_usage":100},"system_cpu_usage":0},
			  "memory_stats":{"usage":3145728,"limit":4194304,"stats":{"inactive_file":1048576}},
			  "networks":{"eth0":{"rx_bytes":2048,"tx_bytes":1024}},
			  "blkio_stats":{"io_service_bytes_recursive":[{"op":"Read","value":512},{"op":"Write","value":256}]},
			  "pids_stats":{"current":7}
			}`)
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	engine, _ := NewEngine(server.URL)
	metrics, err := engine.ContainerStats(context.Background(), "my-app")
	if err != nil {
		t.Fatal(err)
	}
	if len(metrics) != 1 {
		t.Fatalf("metrics = %#v", metrics)
	}
	metric := metrics[0]
	if metric.ID != "cid" || metric.Name != "hv-my-app-web-1" || metric.Project != "my-app" || metric.Service != "web" {
		t.Fatalf("identity = %#v", metric)
	}
	if metric.CPUPercent != "20.00%" || metric.MemoryUsage != "2MiB / 4MiB" ||
		metric.NetIO != "2KiB / 1KiB" || metric.BlockIO != "512B / 256B" || metric.PIDs != "7" {
		t.Fatalf("metric = %#v", metric)
	}
}

func TestEngineVolumeTransfer(t *testing.T) {
	sourceRoot := t.TempDir()
	targetRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(sourceRoot, "hello.txt"), []byte("world"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetRoot, "old.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/volumes/source":
			_, _ = io.WriteString(w, `{"Name":"source","Mountpoint":"`+sourceRoot+`"}`)
		case "/volumes/target":
			_, _ = io.WriteString(w, `{"Name":"target","Mountpoint":"`+targetRoot+`"}`)
		case "/volumes/missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such volume"}`)
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	engine, _ := NewEngine(server.URL)
	var archive bytes.Buffer
	if err := engine.BackupVolume(context.Background(), "source", &archive); err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(bytes.NewReader(archive.Bytes()))
	found := false
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == "hello.txt" {
			data, _ := io.ReadAll(reader)
			if string(data) != "world" {
				t.Fatalf("archive content = %q", data)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("archive did not contain hello.txt")
	}
	if err := engine.RestoreVolume(context.Background(), "target", bytes.NewReader(archive.Bytes())); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(targetRoot, "hello.txt")); err != nil || string(data) != "world" {
		t.Fatalf("restored = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(targetRoot, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("old file still exists: %v", err)
	}
	if err := engine.BackupVolume(context.Background(), "missing", io.Discard); !IsCode(err, "not_found") {
		t.Fatalf("missing volume err = %v", err)
	}
}

func TestEngineUnixSocketAndOpen(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "engine.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_ping" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, "OK")
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	engine, err := NewEngine("unix://" + socket)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := NewEngine("bad://endpoint"); err == nil {
		t.Fatal("expected unsupported endpoint error")
	}
	if _, err := NewEngine("unix://relative.sock"); err == nil {
		t.Fatal("expected invalid unix endpoint error")
	}

	t.Setenv("HARDVOXEL_RUNTIME", "cli")
	t.Setenv("HARDVOXEL_ENGINE_URL", "")
	cliRuntime, err := Open("docker", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cliRuntime.(*CLI); !ok {
		t.Fatalf("cli runtime = %T", cliRuntime)
	}

	t.Setenv("HARDVOXEL_RUNTIME", "engine")
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "OK")
	}))
	defer httpServer.Close()
	engineRuntime, err := Open("docker", httpServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := engineRuntime.(*Engine); !ok {
		t.Fatalf("engine runtime = %T", engineRuntime)
	}
	if _, err := Open("docker", "http://127.0.0.1:1"); err == nil {
		t.Fatal("expected unavailable endpoint error")
	}

	t.Setenv("HARDVOXEL_RUNTIME", "invalid")
	if _, err := Open("docker", ""); err == nil {
		t.Fatal("expected invalid mode error")
	}
}
