package runtime

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// ConvertDockerRun converts a `docker run ...` or `podman run ...` command into a clean compose.yaml string.
func ConvertDockerRun(command string) (string, error) {
	tokens, err := tokenizeShell(command)
	if err != nil {
		return "", err
	}
	if len(tokens) == 0 {
		return "", errors.New("empty command")
	}

	// Skip optional leading binary & "run"
	idx := 0
	if tokens[idx] == "docker" || tokens[idx] == "podman" {
		idx++
	}
	if idx < len(tokens) && tokens[idx] == "run" {
		idx++
	}

	var (
		name       string
		restart    string
		hostname   string
		user       string
		workdir    string
		network    string
		privileged bool
		ports      []string
		volumes    []string
		env        []string
		labels     []string
		image      string
		cmdArgs    []string
	)

	takeValue := func(flag string, i *int) (string, error) {
		if *i+1 >= len(tokens) {
			return "", fmt.Errorf("flag %s requires a value", flag)
		}
		*i++
		return tokens[*i], nil
	}

	for i := idx; i < len(tokens); i++ {
		tok := tokens[i]
		if image != "" {
			cmdArgs = append(cmdArgs, tok)
			continue
		}

		// Handle --flag=value
		if strings.HasPrefix(tok, "--") && strings.Contains(tok, "=") {
			parts := strings.SplitN(tok, "=", 2)
			key, val := parts[0], parts[1]
			switch key {
			case "--name":
				name = val
			case "--publish":
				ports = append(ports, val)
			case "--volume":
				volumes = append(volumes, val)
			case "--env":
				env = append(env, val)
			case "--restart":
				restart = val
			case "--network", "--net":
				network = val
			case "--label":
				labels = append(labels, val)
			case "--hostname":
				hostname = val
			case "--user":
				user = val
			case "--workdir":
				workdir = val
			case "--privileged":
				privileged = val != "false"
			}
			continue
		}

		switch tok {
		case "-d", "--detach", "-i", "--interactive", "-t", "--tty", "-it", "-ti", "--rm":
			continue
		case "--privileged":
			privileged = true
		case "--name":
			v, err := takeValue(tok, &i)
			if err != nil {
				return "", err
			}
			name = v
		case "-p", "--publish":
			v, err := takeValue(tok, &i)
			if err != nil {
				return "", err
			}
			ports = append(ports, v)
		case "-v", "--volume":
			v, err := takeValue(tok, &i)
			if err != nil {
				return "", err
			}
			volumes = append(volumes, v)
		case "-e", "--env":
			v, err := takeValue(tok, &i)
			if err != nil {
				return "", err
			}
			env = append(env, v)
		case "--restart":
			v, err := takeValue(tok, &i)
			if err != nil {
				return "", err
			}
			restart = v
		case "--network", "--net":
			v, err := takeValue(tok, &i)
			if err != nil {
				return "", err
			}
			network = v
		case "-l", "--label":
			v, err := takeValue(tok, &i)
			if err != nil {
				return "", err
			}
			labels = append(labels, v)
		case "-h", "--hostname":
			v, err := takeValue(tok, &i)
			if err != nil {
				return "", err
			}
			hostname = v
		case "-u", "--user":
			v, err := takeValue(tok, &i)
			if err != nil {
				return "", err
			}
			user = v
		case "-w", "--workdir":
			v, err := takeValue(tok, &i)
			if err != nil {
				return "", err
			}
			workdir = v
		default:
			if strings.HasPrefix(tok, "-") {
				// Unknown flag with possible value skipped conservatively if next doesn't start with -
				continue
			}
			image = tok
		}
	}

	if image == "" {
		return "", errors.New("no container image found in command")
	}

	svcName := name
	if svcName == "" {
		base := path.Base(strings.Split(image, ":")[0])
		svcName = sanitizeServiceName(base)
	} else {
		svcName = sanitizeServiceName(svcName)
	}

	svc := map[string]any{
		"image": image,
	}
	if name != "" {
		svc["container_name"] = name
	}
	if restart != "" {
		svc["restart"] = restart
	}
	if hostname != "" {
		svc["hostname"] = hostname
	}
	if user != "" {
		svc["user"] = user
	}
	if workdir != "" {
		svc["working_dir"] = workdir
	}
	if privileged {
		svc["privileged"] = true
	}
	if len(ports) > 0 {
		svc["ports"] = ports
	}
	if len(volumes) > 0 {
		svc["volumes"] = volumes
	}
	if len(env) > 0 {
		svc["environment"] = env
	}
	if len(labels) > 0 {
		svc["labels"] = labels
	}
	if len(cmdArgs) > 0 {
		svc["command"] = cmdArgs
	}

	doc := map[string]any{
		"services": map[string]any{
			svcName: svc,
		},
	}
	if network != "" {
		if network == "host" || network == "none" {
			svc["network_mode"] = network
		} else {
			svc["networks"] = []string{network}
			doc["networks"] = map[string]any{
				network: map[string]any{"external": true},
			}
		}
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return "", err
	}
	_ = enc.Close()
	return buf.String(), nil
}

func sanitizeServiceName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "app"
	}
	return res
}

func tokenizeShell(input string) ([]string, error) {
	// Normalize line-continuation backslashes
	input = strings.ReplaceAll(input, "\\\r\n", " ")
	input = strings.ReplaceAll(input, "\\\n", " ")

	var tokens []string
	var cur strings.Builder
	inToken := false
	quote := byte(0)

	for i := 0; i < len(input); i++ {
		ch := input[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
				continue
			}
			if quote == '"' && ch == '\\' && i+1 < len(input) {
				i++
				cur.WriteByte(input[i])
				continue
			}
			cur.WriteByte(ch)
			continue
		}

		switch ch {
		case '\'', '"':
			quote = ch
			inToken = true
		case '\\':
			if i+1 < len(input) {
				i++
				cur.WriteByte(input[i])
				inToken = true
			}
		case ' ', '\t', '\n', '\r':
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteByte(ch)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote in command")
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, nil
}
