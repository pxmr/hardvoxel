package config

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestV1ConfigSchemaContract(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  []string
	}{
		{
			name:  "Config",
			value: Config{},
			want:  []string{"project", "services", "version"},
		},
		{
			name:  "Service",
			value: Service{},
			want: []string{
				"domain", "env", "env_from_secrets", "gid", "healthcheck", "image",
				"port", "ports", "read_only", "resources", "restart", "secrets",
				"strategy", "uid", "volumes",
			},
		},
		{
			name:  "Healthcheck",
			value: Healthcheck{},
			want:  []string{"interval", "path", "port", "retries", "start_period", "timeout"},
		},
		{
			name:  "Resources",
			value: Resources{},
			want:  []string{"cpus", "memory", "pids"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := jsonFieldNames(reflect.TypeOf(test.value))
			if strings.Join(got, ",") != strings.Join(test.want, ",") {
				t.Fatalf("%s schema fields = %v, want %v; update docs and VERSIONING.md for any contract change", test.name, got, test.want)
			}
		})
	}
}

func jsonFieldNames(typ reflect.Type) []string {
	fields := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		tag := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		if tag != "" && tag != "-" {
			fields = append(fields, tag)
		}
	}
	sort.Strings(fields)
	return fields
}

func TestV1ConfigVersionContract(t *testing.T) {
	for _, version := range []string{"", `"version":1,`} {
		document := `{` + version + `"project":"my-app","services":{"web":{"image":"nginx"}}}`
		parsed, err := Parse([]byte(document), "config", Options{})
		if err != nil {
			t.Fatalf("version %q rejected: %v", version, err)
		}
		if parsed.Version != 1 {
			t.Fatalf("parsed version = %d", parsed.Version)
		}
	}
	for _, version := range []string{"0", "2"} {
		document := `{"version":` + version + `,"project":"my-app","services":{"web":{"image":"nginx"}}}`
		if _, err := Parse([]byte(document), "config", Options{}); err == nil || !strings.Contains(err.Error(), "version must be 1") {
			t.Fatalf("version %s error = %v", version, err)
		}
	}
}

func TestV1ConfigUnknownFieldsRejected(t *testing.T) {
	for name, document := range map[string]string{
		"top-level field": `{"project":"my-app","services":{"web":{"image":"nginx"}},"unknown":true}`,
		"environment field": `{"project":"my-app","services":{"web":{"image":"nginx"}},"environments":{` +
			`"staging":{"unknown":true}}}`,
	} {
		if _, err := Parse([]byte(document), "config", Options{}); err == nil {
			t.Fatalf("%s was not rejected", name)
		}
	}
}
