package recoverylaunch

import (
	"errors"
	"maps"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

var errInvalidProject = errors.New("unsupported Compose project")

// Only recovered files participate in substitution. In particular there is no
// process environment fallback, shell evaluation or implicit unset value.
func expandValue(text string, values FixedEnvironment, fallback ...FixedEnvironment) (string, error) {
	if !strings.Contains(text, "$") {
		return text, nil
	}
	var out strings.Builder
	for len(text) > 0 {
		before, tail, found := strings.Cut(text, "$")
		out.WriteString(before)
		if !found {
			break
		}
		text = tail
		if strings.HasPrefix(text, "$") {
			out.WriteByte('$')
			text = text[1:]
			continue
		}
		braced := strings.HasPrefix(text, "{")
		if braced {
			text = text[1:]
		}
		i := 0
		for i < len(text) && (text[i] == '_' || text[i] >= 'A' && text[i] <= 'Z' || text[i] >= 'a' && text[i] <= 'z' || i > 0 && text[i] >= '0' && text[i] <= '9') {
			i++
		}
		if i == 0 {
			return "", errInvalidProject
		}
		value, set := values[text[:i]]
		if !set && len(fallback) > 0 {
			value, set = fallback[0][text[:i]]
		}
		text = text[i:]
		if braced {
			expr, rest, ok := strings.Cut(text, "}")
			if !ok || strings.Contains(expr, "$") {
				return "", errInvalidProject
			}
			text = rest
			if expr != "" {
				if expr[0] == ':' {
					set = set && value != ""
					expr = expr[1:]
				}
				if expr == "" {
					return "", errInvalidProject
				}
				switch expr[0] {
				case '-':
					if !set {
						value = expr[1:]
						set = true
					}
				case '?':
				case '+':
					if set {
						value = expr[1:]
					} else {
						value = ""
					}
					set = true
				default:
					return "", errInvalidProject
				}
			}
		}
		if !set || out.Len()+len(value) > maxManifestBytes {
			return "", errInvalidProject
		}
		out.WriteString(value)
	}
	return out.String(), nil
}

func parseDotEnv(data []byte, base, values FixedEnvironment) error {
	if !utf8.Valid(data) {
		return errInvalidProject
	}
	size := 0
	for line := range strings.SplitSeq(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		key, val, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if !ok || !envName.MatchString(key) {
			return errInvalidProject
		}
		literal := strings.HasPrefix(val, "'")
		if literal || strings.HasPrefix(val, "\"") {
			i := 1
			for i < len(val) && val[i] != val[0] {
				if val[i] == '\\' {
					i++
				}
				i++
			}
			if i >= len(val) {
				return errInvalidProject
			}
			if tail := strings.TrimSpace(val[i+1:]); tail != "" && tail[0] != '#' {
				return errInvalidProject
			}
			if literal {
				val = strings.ReplaceAll(val[1:i], `\'`, `'`)
			} else {
				v, err := strconv.Unquote(val[:i+1])
				if err != nil {
					return errInvalidProject
				}
				val = v
			}
		} else {
			val, _, _ = strings.Cut(val, " #")
			val = strings.TrimSpace(val)
		}
		if !literal {
			v, err := expandValue(val, base, values)
			if err != nil {
				return err
			}
			val = v
		}
		size += len(val)
		if size > maxManifestBytes || strings.ContainsAny(val, "\x00\r\n") || !utf8.ValidString(val) {
			return errInvalidProject
		}
		values[key] = val
	}
	return nil
}

func serviceEnvironment(s map[string]*yaml.Node, vars FixedEnvironment, read func(string) ([]byte, error)) (FixedEnvironment, error) {
	env := FixedEnvironment{}
	var explicit FixedEnvironment
	if n := s["environment"]; n != nil {
		if n.Kind == yaml.SequenceNode {
			for _, v := range n.Content {
				if !strings.Contains(v.Value, "=") {
					val, ok := vars[v.Value]
					if !ok {
						return nil, errInvalidProject
					}
					v.Value += "=" + val
				}
			}
		}
		var ok bool
		explicit, ok = parseEnvironment(n, true)
		if !ok {
			return nil, errInvalidProject
		}
	}
	if files := s["env_file"]; files != nil {
		// Compose interpolates file values using project variables first, then
		// inline overrides, then values already parsed in declaration order.
		base := vars
		if len(explicit) > 0 {
			base = maps.Clone(explicit)
			maps.Copy(base, vars)
		}
		list := []*yaml.Node{files}
		if files.Kind == yaml.SequenceNode {
			list = files.Content
		}
		for _, file := range list {
			if !scalar(file) {
				return nil, errInvalidProject
			}
			data, err := read(strings.TrimPrefix(file.Value, "./"))
			if err != nil {
				return nil, err
			}
			if err = parseDotEnv(data, base, env); err != nil {
				return nil, err
			}
		}
	}
	maps.Copy(env, explicit)
	return env, nil
}
