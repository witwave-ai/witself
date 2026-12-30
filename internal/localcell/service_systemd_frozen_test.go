//go:build !windows

package localcell

import "testing"

// Every later host is started by this unit because updates never rewrite it.
// A change to this text needs a ruling.
func TestServiceSystemdFrozenUnit(t *testing.T) {
	unit, err := RenderSystemdUserUnit(ServiceDescriptor{
		InstallationID: "lc_abcdefghijklmnop",
		UID:            "1000",
		Root:           "/srv/local cell",
		Runtime:        "local",
		Scope:          "user",
		Adapter:        "systemd-user",
		Payload:        ServicePayload{Host: "/srv/local cell/witself-service-host", Generation: "lc_abcdefghijklmnop-1"},
	})
	if err != nil {
		t.Fatal("the systemd renderer refused the frozen unit fixture")
	}
	const want = `[Unit]
Description=Witself local cell witself-cell-lc_abcdefghijklmnop.service

[Service]
Type=simple
Environment=WITSELF_RUNTIME=local
Environment=WITSELF_LOCALCELL_INSTALLATION=lc_abcdefghijklmnop
ExecStart="/srv/local cell/witself-service-host"
Restart=no
KillMode=mixed
TimeoutStopSec=90s

[Install]
WantedBy=default.target
`
	if string(unit) != want {
		t.Fatal("the rendered systemd unit differs from the frozen text")
	}
}
