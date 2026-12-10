package core

import "strings"

var tshCommands = map[string]struct{}{
	"status": {}, "login": {}, "logout": {}, "beams": {}, "phase": {}, "ssh": {}, "app": {}, "apps": {},
	"db": {}, "kube": {}, "mcp": {}, "git": {}, "windows": {}, "proxy": {}, "config": {},
	"ls": {}, "request": {}, "recordings": {}, "workload-identity": {}, "version": {}, "help": {},
}

// PinTshArgv forces --add-keys-to-agent=no and pins --proxy for every
// command except status.
func PinTshArgv(argv []string, proxy, cluster string) []string {
	_ = cluster
	if len(argv) == 0 || argv[0] != "tsh" {
		return argv
	}
	var rest []string
	firstCmd := ""
	statusProxy := []string{}
	skipValue := false
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if skipValue {
			rest = append(rest, a)
			skipValue = false
			continue
		}
		if a == "--" {
			rest = append(rest, argv[i:]...)
			break
		}
		switch {
		case a == "--proxy" || strings.HasPrefix(a, "--proxy="):
			if a == "--proxy" && i+1 < len(argv) {
				statusProxy = []string{"--proxy", argv[i+1]}
				i++
			} else if strings.HasPrefix(a, "--proxy=") {
				statusProxy = []string{a}
			}
		case a == "--cluster" || strings.HasPrefix(a, "--cluster="):
			if a == "--cluster" && i+1 < len(argv) {
				i++
			}
		case a == "--add-keys-to-agent" || strings.HasPrefix(a, "--add-keys-to-agent="):
			if a == "--add-keys-to-agent" {
				i++
			}
		default:
			if strings.HasPrefix(a, "-") && !strings.Contains(a, "=") {
				rest = append(rest, a)
				if takesValue(a) {
					skipValue = true
				}
				continue
			}
			if !strings.HasPrefix(a, "-") {
				if _, ok := tshCommands[a]; ok && firstCmd == "" {
					firstCmd = a
				}
			}
			rest = append(rest, a)
		}
	}
	out := []string{"tsh", "--add-keys-to-agent=no"}
	if firstCmd == "status" {
		out = append(out, statusProxy...)
	} else if proxy != "" {
		out = append(out, "--proxy="+proxy)
	}
	return append(out, rest...)
}

func takesValue(flag string) bool {
	switch flag {
	case "-i", "--identity", "--login", "--user", "--cluster", "--ttl", "--format", "-f", "--region", "--phase", "--port", "--query", "--proxy":
		return true
	default:
		return false
	}
}
