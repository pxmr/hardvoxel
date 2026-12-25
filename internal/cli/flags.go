package cli

import (
	"fmt"
	"strconv"
	"strings"
)

const defaultAdminSocket = "/run/hardvoxel/admin.sock"

// Flags are the CLI options.
type Flags struct {
	Config         string
	Server         string
	JSON           bool
	Force          bool
	Restart        bool
	Follow         bool
	Project        string
	SSH            string
	Name           string
	Scopes         string
	ExpiresInDays  *int
	NoExpiry       bool
	Limit          int
	TokenStdin     bool
	Yes            bool
	AdminSocket    string
	StatePath      string
	To             string
	From           string
	TTL            string
	Environment    string
	IncludeSecrets bool
	SecretsPath    string
	PassphraseFile string
	Lines          int
	Help           bool
	Version        bool
}

// ParseArgs parses flags anywhere in the argument list.
func ParseArgs(args []string) (Flags, []string, error) {
	expiry := 90
	flags := Flags{
		Config:        "hardvoxel.json",
		Follow:        true,
		Scopes:        "deploy,read",
		ExpiresInDays: &expiry,
		Limit:         100,
		TTL:           "24h",
		Lines:         100,
		AdminSocket:   defaultAdminSocket,
	}
	var positional []string

	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch {
		case arg == "-h" || arg == "--help":
			flags.Help = true
		case arg == "--version":
			flags.Version = true
		case arg == "-c" || arg == "--config":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.Config = value
		case strings.HasPrefix(arg, "--config="):
			flags.Config = strings.TrimPrefix(arg, "--config=")
		case arg == "--server":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.Server = value
		case strings.HasPrefix(arg, "--server="):
			flags.Server = strings.TrimPrefix(arg, "--server=")
		case arg == "--json":
			flags.JSON = true
		case arg == "--force":
			flags.Force = true
		case arg == "--restart":
			flags.Restart = true
		case arg == "--follow":
			flags.Follow = true
		case arg == "--no-follow":
			flags.Follow = false
		case arg == "--project":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.Project = value
		case strings.HasPrefix(arg, "--project="):
			flags.Project = strings.TrimPrefix(arg, "--project=")
		case arg == "--ssh":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.SSH = value
		case strings.HasPrefix(arg, "--ssh="):
			flags.SSH = strings.TrimPrefix(arg, "--ssh=")
		case arg == "--name":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.Name = value
		case strings.HasPrefix(arg, "--name="):
			flags.Name = strings.TrimPrefix(arg, "--name=")
		case arg == "--scopes":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.Scopes = value
		case strings.HasPrefix(arg, "--scopes="):
			flags.Scopes = strings.TrimPrefix(arg, "--scopes=")
		case arg == "--expires-in-days":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			expiry, err := parseExpiry(value)
			if err != nil {
				return flags, nil, err
			}
			flags.ExpiresInDays = expiry
		case strings.HasPrefix(arg, "--expires-in-days="):
			expiry, err := parseExpiry(strings.TrimPrefix(arg, "--expires-in-days="))
			if err != nil {
				return flags, nil, err
			}
			flags.ExpiresInDays = expiry
		case arg == "--no-expiry":
			flags.NoExpiry = true
		case arg == "--limit":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			limit, err := parseLimit(value)
			if err != nil {
				return flags, nil, err
			}
			flags.Limit = limit
		case strings.HasPrefix(arg, "--limit="):
			limit, err := parseLimit(strings.TrimPrefix(arg, "--limit="))
			if err != nil {
				return flags, nil, err
			}
			flags.Limit = limit
		case arg == "--token-stdin":
			flags.TokenStdin = true
		case arg == "--yes" || arg == "-y":
			flags.Yes = true
		case arg == "--admin-socket":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.AdminSocket = value
		case strings.HasPrefix(arg, "--admin-socket="):
			flags.AdminSocket = strings.TrimPrefix(arg, "--admin-socket=")
		case arg == "--state":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.StatePath = value
		case strings.HasPrefix(arg, "--state="):
			flags.StatePath = strings.TrimPrefix(arg, "--state=")
		case arg == "--to":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.To = value
		case strings.HasPrefix(arg, "--to="):
			flags.To = strings.TrimPrefix(arg, "--to=")
		case arg == "--from":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.From = value
		case strings.HasPrefix(arg, "--from="):
			flags.From = strings.TrimPrefix(arg, "--from=")
		case arg == "--ttl":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.TTL = value
		case strings.HasPrefix(arg, "--ttl="):
			flags.TTL = strings.TrimPrefix(arg, "--ttl=")
		case arg == "--env":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.Environment = value
		case strings.HasPrefix(arg, "--env="):
			flags.Environment = strings.TrimPrefix(arg, "--env=")
		case arg == "--include-secrets":
			flags.IncludeSecrets = true
		case arg == "--secrets":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.SecretsPath = value
		case strings.HasPrefix(arg, "--secrets="):
			flags.SecretsPath = strings.TrimPrefix(arg, "--secrets=")
		case arg == "--passphrase-file":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			flags.PassphraseFile = value
		case strings.HasPrefix(arg, "--passphrase-file="):
			flags.PassphraseFile = strings.TrimPrefix(arg, "--passphrase-file=")
		case arg == "--lines":
			value, err := needValue(args, &index, arg)
			if err != nil {
				return flags, nil, err
			}
			lines, err := parseLines(value)
			if err != nil {
				return flags, nil, err
			}
			flags.Lines = lines
		case strings.HasPrefix(arg, "--lines="):
			lines, err := parseLines(strings.TrimPrefix(arg, "--lines="))
			if err != nil {
				return flags, nil, err
			}
			flags.Lines = lines
		case strings.HasPrefix(arg, "-"):
			return flags, nil, fmt.Errorf("unknown option %q. Run \"hardvoxel help\"", arg)
		default:
			positional = append(positional, arg)
		}
	}

	if flags.NoExpiry {
		flags.ExpiresInDays = nil
	}
	return flags, positional, nil
}

func needValue(args []string, index *int, flag string) (string, error) {
	*index++
	if *index >= len(args) || strings.HasPrefix(args[*index], "--") {
		return "", fmt.Errorf("%s needs a value", flag)
	}
	return args[*index], nil
}

func parseExpiry(value string) (*int, error) {
	if value == "none" {
		return nil, nil
	}
	days, err := strconv.Atoi(value)
	if err != nil || days < 1 {
		return nil, fmt.Errorf("--expires-in-days must be a positive integer or none")
	}
	return &days, nil
}

func parseLimit(value string) (int, error) {
	limit, err := strconv.Atoi(value)
	if err != nil || limit < 1 || limit > 1000 {
		return 0, fmt.Errorf("--limit must be an integer between 1 and 1000")
	}
	return limit, nil
}

func parseLines(value string) (int, error) {
	lines, err := strconv.Atoi(value)
	if err != nil || lines < 1 || lines > 5000 {
		return 0, fmt.Errorf("--lines must be an integer between 1 and 5000")
	}
	return lines, nil
}

func parseScopes(value string) ([]string, error) {
	parts := strings.Split(value, ",")
	seen := map[string]bool{}
	var scopes []string
	for _, part := range parts {
		scope := strings.TrimSpace(part)
		if scope == "" {
			continue
		}
		if scope != "deploy" && scope != "read" {
			return nil, fmt.Errorf(`scopes may only contain "deploy" and "read"`)
		}
		if !seen[scope] {
			seen[scope] = true
			scopes = append(scopes, scope)
		}
	}
	if len(scopes) == 0 {
		return nil, fmt.Errorf("--scopes cannot be empty")
	}
	return scopes, nil
}
