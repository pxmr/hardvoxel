package runtime

import (
	"context"
	"io"
	"testing"
)

type statsRunner struct {
	outputs []string
	calls   int
}

func (s *statsRunner) Run(_ context.Context, _ string, _ []string, stdout, stderr io.Writer) error {
	if s.calls < len(s.outputs) {
		_, _ = io.WriteString(stdout, s.outputs[s.calls])
	}
	s.calls++
	return nil
}

func TestContainerStats(t *testing.T) {
	runner := &statsRunner{outputs: []string{
		"cid1\n",
		`[{"Id":"cid1","Name":"/hv-my-app-web-1","Config":{"Labels":{"hardvoxel.service":"web"}}}]`,
		"cid1\thv-my-app-web-1\t1.5%\t10MiB / 1GiB\t1kB / 2kB\t0B / 0B\t3\n",
	}}
	client := &CLI{Command: "docker", Runner: runner}
	metrics, err := client.ContainerStats(context.Background(), "my-app")
	if err != nil {
		t.Fatal(err)
	}
	if len(metrics) != 1 {
		t.Fatalf("metrics = %#v", metrics)
	}
	metric := metrics[0]
	if metric.Service != "web" || metric.CPUPercent != "1.5%" || metric.MemoryUsage != "10MiB / 1GiB" || metric.PIDs != "3" {
		t.Fatalf("metric = %#v", metric)
	}
}
