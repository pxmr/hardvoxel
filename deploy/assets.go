// Package deploy embeds the systemd units and Caddy bootstrap profiles shipped
// by the Hardvoxel installer.
package deploy

import "embed"

// FS contains the embedded deployment assets.
//
//go:embed caddy/*.json caddy/release.env systemd/*.service
var FS embed.FS
