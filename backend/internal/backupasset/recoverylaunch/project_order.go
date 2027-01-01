package recoverylaunch

import (
	"maps"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Keep the compiler and split preflight on the same host grammar. A single
// dependency can correspond to several independently consumed variables.
func environmentHost(key, value string) (host, port string, u *url.URL) {
	if strings.Contains(value, "://") {
		parsed, err := url.Parse(value)
		if err != nil || parsed.Hostname() == "" {
			return "", "", nil
		}
		return parsed.Hostname(), parsed.Port(), parsed
	}
	if !strings.HasSuffix(key, "_HOST") && key != "PGHOST" && key != "DBHOST" && !strings.HasSuffix(key, "_ADDR") {
		return "", "", nil
	}
	if h, p, err := net.SplitHostPort(value); err == nil {
		return h, p, nil
	}
	return value, "", nil
}

// Order locally named dependencies before consumers and translate only complete
// host fields. Never substitute substrings in passwords, paths or query values.
func orderServices(spec *ComposeSpec, containers map[string]string) bool {
	counts := map[string]int{}
	projects := map[string]int{}
	aliases := map[string]string{}
	names := map[string]int{}
	local := map[string]string{}
	for _, s := range spec.Services {
		counts[s.Name]++
		if _, ok := projects[s.ProjectDir]; !ok {
			projects[s.ProjectDir] = len(projects) + 1
		}
	}
	for i := range spec.Services {
		s := &spec.Services[i]
		original := s.SourceName
		if original == "" {
			original = s.Name
		}
		if counts[original] > 1 && s.SourceKey == "" {
			s.Name = "p" + strconv.Itoa(projects[s.ProjectDir]) + "-" + original
		}
		if _, exists := names[s.Name]; exists || len(s.Name) > 255 {
			return false
		}
		names[s.Name] = i
		local[s.ProjectDir+"\x00"+original] = s.Name
		if s.ContainerName != "" {
			if aliases[s.ContainerName] != "" {
				return false
			}
			aliases[s.ContainerName] = s.Name
		}
		for j := range s.Mounts {
			s.Mounts[j].Service = s.Name
		}
	}
	// Follow-up discovery inspects each source separately. Use the verified
	// full delivery to resolve aliases for services in a different source.
	for svc, container := range containers {
		if _, localService := names[svc]; localService {
			continue
		}
		if container == "" || aliases[container] != "" || aliases[svc] != "" {
			return false
		}
		aliases[container] = svc
		aliases[svc] = svc
	}
	for alias, target := range aliases {
		if _, ok := names[alias]; ok && target != alias {
			return false
		}
	}
	for i := range spec.Services {
		s := &spec.Services[i]
		deps := map[string]bool{}
		lookup := func(host string) string {
			if n := local[s.ProjectDir+"\x00"+host]; n != "" {
				return n
			}
			if _, ok := names[host]; ok {
				return host
			}
			return aliases[host]
		}
		for _, d := range s.DependsOn {
			n := lookup(d)
			if n == "" || n == s.Name {
				return false
			}
			deps[n] = true
		}
		for k, v := range s.Environment {
			host, port, u := environmentHost(k, v)
			if host == "" {
				continue
			}
			target := lookup(host)
			if target == "" {
				continue
			}
			if target != s.Name {
				deps[target] = true
			}
			if target == host {
				continue
			}
			if s.OriginalEnvironment == nil {
				s.OriginalEnvironment = maps.Clone(s.Environment)
			}
			if port != "" {
				target = net.JoinHostPort(target, port)
			}
			if u != nil {
				u.Host = target
				target = u.String()
			}
			s.Environment[k] = target
		}
		s.DependsOn = nil
		for dep := range deps {
			s.DependsOn = append(s.DependsOn, dep)
		}
		sort.Strings(s.DependsOn)
	}
	ordered := make([]ComposeService, 0, len(spec.Services))
	state := make([]byte, len(spec.Services))
	var visit func(int) bool
	visit = func(i int) bool {
		if state[i] != 0 {
			return state[i] == 2
		}
		state[i] = 1
		s := spec.Services[i]
		for _, d := range s.DependsOn {
			if next, localService := names[d]; localService && !visit(next) {
				return false
			}
		}
		state[i] = 2
		ordered = append(ordered, s)
		return true
	}
	for i := range spec.Services {
		if !visit(i) {
			return false
		}
	}
	spec.Services = ordered
	return true
}
