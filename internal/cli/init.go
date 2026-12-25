package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/pxmr/hardvoxel/internal/config"
)

func initCommand(args []string, flags Flags, out io.Writer) error {
	project := first(args)
	if project == "" {
		project = flags.Project
	}
	if project == "" {
		project = starterProjectName()
	}

	cwd, _ := os.Getwd()
	path := flags.Config
	if path == "" {
		path = "hardvoxel.json"
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	if !flags.Force {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("config already exists: %s (use --force to overwrite)", path)
		} else if !os.IsNotExist(err) {
			return err
		}
	}

	domain := "app.example.com"
	port := 80
	starter := config.Config{
		Version: 1,
		Project: project,
		Services: map[string]config.Service{
			"web": {
				Image:   "nginx:1.27-alpine",
				Restart: "unless-stopped",
			},
		},
	}
	target, err := resolveTarget(flags)
	if err != nil {
		return err
	}
	next := `Next: edit domain and image, then run "hardvoxel up".`
	if target.Local {
		starter.Services["web"] = config.Service{
			Image:   "nginx:1.27-alpine",
			Ports:   []string{"8080:80"},
			Restart: "unless-stopped",
		}
		next = `Next: edit image and ports, then run "hardvoxel up".`
	} else {
		web := starter.Services["web"]
		web.Domain = &domain
		web.Port = &port
		starter.Services["web"] = web
	}
	data, err := json.MarshalIndent(starter, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if _, err := config.Parse(data, path, config.Options{Capabilities: configCapabilities(target)}); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	if flags.JSON {
		return printJSON(out, map[string]string{"config": path, "project": project})
	}
	fmt.Fprintf(out, "Wrote %s\n", path)
	fmt.Fprintf(out, "Project: %s\n", project)
	fmt.Fprintln(out, next)
	return nil
}

func starterProjectName() string {
	cwd, err := os.Getwd()
	if err != nil {
		return "my-app"
	}
	base := strings.ToLower(filepath.Base(cwd))
	var builder strings.Builder
	for _, char := range base {
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') || char == '-' {
			builder.WriteRune(char)
		} else {
			builder.WriteRune('-')
		}
	}
	name := strings.Trim(builder.String(), "-")
	if len(name) > 63 {
		name = name[:63]
	}
	if name == "" || !((name[0] >= 'a' && name[0] <= 'z') || (name[0] >= '0' && name[0] <= '9')) {
		return "my-app"
	}
	return name
}
