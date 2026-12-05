package security

import (
	"context"
	"fmt"
	"net/netip"
	"os/exec"
	"strings"
	"time"
)

// Jails are the fail2ban jails install.sh sets up.
var Jails = []string{"sshd", "wpp-wplogin"}

// Banned returns the addresses a jail currently blocks.
func Banned(ctx context.Context, jail string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "fail2ban-client", "status", jail).Output()
	if err != nil {
		return nil, fmt.Errorf("fail2ban status %s: %w", jail, err)
	}
	return parseBanned(string(out)), nil
}

func parseBanned(out string) []string {
	var ips []string
	for line := range strings.Lines(out) {
		_, list, ok := strings.Cut(line, "Banned IP list:")
		if !ok {
			continue
		}
		for _, word := range strings.Fields(list) {
			if ip, err := netip.ParseAddr(word); err == nil {
				ips = append(ips, ip.String())
			}
		}
	}
	return ips
}
