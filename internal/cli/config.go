package cli

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// flagToConfigKey maps every CLI flag name (short and long) to its JSON config key.
var flagToConfigKey = map[string]string{
	"o":               "output",
	"output":          "output",
	"filename-times":  "filename_times",
	"approx":          "approx",
	"dry-run":         "dry_run",
	"from":            "from",
	"to":              "to",
	"s":               "target_filesize",
	"target-filesize": "target_filesize",
	"a":               "audio_br",
	"audio-br":        "audio_br",
	"c":               "codec",
	"codec":           "codec",
	"v":               "verbose",
	"verbose":         "verbose",
	"x":               "crop",
	"crop":            "crop",
	"r":               "resolution",
	"resolution":      "resolution",
	"f":               "framerate",
	"framerate":       "framerate",
	"an":              "no_audio",
	"no-audio":        "no_audio",
	"amix":            "amix",
	"amix-normalize":  "amix_normalize",
	"astreams":        "astreams",
	"config":          "config",
	"no-config":       "no_config",
	"web":             "web",
	"p":               "port",
	"port":            "port",
}

// validConfigKeys lists every setting allowed in a JSON configuration file.
var validConfigKeys = []string{
	"amix",
	"amix_normalize",
	"approx",
	"astreams",
	"audio_br",
	"codec",
	"config",
	"crop",
	"dry_run",
	"filename",
	"filename_times",
	"framerate",
	"from",
	"no_audio",
	"no_config",
	"output",
	"port",
	"resolution",
	"target_filesize",
	"to",
	"verbose",
	"web",
}

// findDefaultConfig looks for ffmpeg4discord/ffmpeg4discord.json under os.UserConfigDir().
func findDefaultConfig(userConfigDir func() (string, error), logger *log.Logger) (string, bool) {
	dir, err := userConfigDir()
	if err != nil {
		logger.Printf("no default configuration files found (%v)", err)
		return "", false
	}

	conf := filepath.Join(dir, "ffmpeg4discord", "ffmpeg4discord.json")
	logger.Printf("checking for %s", conf)
	info, err := os.Stat(conf)
	if err == nil && !info.IsDir() {
		logger.Printf("default config file found at %s", conf)
		return conf, true
	}

	logger.Print("no default configuration files found")
	return "", false
}

// loadConfigChain reads path and follows any nested "config" key without looping on cycles.
// Values in an outer config file override values in the config file it points to.
func loadConfigChain(startPath string, availableCodecs []string) (map[string]any, error) {
	visited := make(map[string]bool)
	merged := make(map[string]any)
	nextPath := startPath

	for nextPath != "" {
		absPath, err := filepath.Abs(nextPath)
		if err != nil {
			return nil, fmt.Errorf("resolve config path %q: %w", nextPath, err)
		}
		if visited[absPath] {
			break
		}
		visited[absPath] = true

		cfg, err := readConfigFile(absPath)
		if err != nil {
			return nil, err
		}
		if err := validateConfigKeys(cfg, absPath, availableCodecs); err != nil {
			return nil, err
		}

		nextPath = ""
		if rawNext, ok := cfg["config"]; ok && rawNext != nil {
			strNext, ok := rawNext.(string)
			if !ok {
				return nil, fmt.Errorf("%s: setting %q must be a string path", absPath, "config")
			}
			nextPath = strNext
		}

		// Keep outer values when already set; fill in missing keys from the nested file.
		for k, v := range cfg {
			if k == "config" || k == "no_config" {
				continue
			}
			if _, exists := merged[k]; !exists {
				merged[k] = v
			}
		}
	}

	return merged, nil
}

func readConfigFile(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if cfg == nil {
		return map[string]any{}, nil
	}
	return cfg, nil
}

func validateConfigKeys(cfg map[string]any, path string, availableCodecs []string) error {
	for key, val := range cfg {
		if !slices.Contains(validConfigKeys, key) {
			msg := fmt.Sprintf("%s has an unknown setting %q.", path, key)
			if suggestion := closestMatch(key, validConfigKeys); suggestion != "" {
				msg += fmt.Sprintf(" Did you mean %q?", suggestion)
			}
			return fmt.Errorf("%s", msg)
		}
		if key == "codec" && val != nil {
			codec, ok := val.(string)
			if !ok || !slices.Contains(availableCodecs, codec) {
				return fmt.Errorf(
					"%s: argument -c/--codec: invalid choice: %v (choose from %s)",
					path, val, strings.Join(availableCodecs, ", "),
				)
			}
		}
	}
	return nil
}

func applyConfig(args *Args, cfg map[string]any, explicit map[string]bool, astreamsOut *any, astreamsSet *bool) error {
	for key, val := range cfg {
		if explicit[key] || val == nil {
			continue
		}
		switch key {
		case "output":
			s, ok := val.(string)
			if !ok {
				return configTypeErr(key, "string", val)
			}
			args.Output = s
		case "filename_times":
			b, ok := val.(bool)
			if !ok {
				return configTypeErr(key, "boolean", val)
			}
			args.FilenameTimes = b
		case "approx":
			b, ok := val.(bool)
			if !ok {
				return configTypeErr(key, "boolean", val)
			}
			args.Approx = b
		case "dry_run":
			b, ok := val.(bool)
			if !ok {
				return configTypeErr(key, "boolean", val)
			}
			args.DryRun = b
		case "from":
			s, err := configStringOrNumber(key, val)
			if err != nil {
				return err
			}
			args.Start = s
		case "to":
			s, err := configStringOrNumber(key, val)
			if err != nil {
				return err
			}
			args.End = s
		case "target_filesize":
			n, ok := val.(float64)
			if !ok {
				return configTypeErr(key, "number", val)
			}
			args.TargetFilesize = n
		case "audio_br":
			n, ok := val.(float64)
			if !ok {
				return configTypeErr(key, "number", val)
			}
			args.AudioBitrate = n
		case "codec":
			s, ok := val.(string)
			if !ok {
				return configTypeErr(key, "string", val)
			}
			args.Codec = s
		case "verbose":
			b, ok := val.(bool)
			if !ok {
				return configTypeErr(key, "boolean", val)
			}
			args.Verbose = b
		case "crop":
			s, ok := val.(string)
			if !ok {
				return configTypeErr(key, "string", val)
			}
			args.Crop = s
		case "resolution":
			// A config file can give a number like "resolution": 720 as well as a string.
			s, err := configStringOrNumber(key, val)
			if err != nil {
				return err
			}
			args.Resolution = s
		case "framerate":
			n, ok := val.(float64)
			if !ok || n != float64(int(n)) {
				return configTypeErr(key, "integer", val)
			}
			args.Framerate = int(n)
		case "no_audio":
			b, ok := val.(bool)
			if !ok {
				return configTypeErr(key, "boolean", val)
			}
			args.NoAudio = b
		case "amix":
			b, ok := val.(bool)
			if !ok {
				return configTypeErr(key, "boolean", val)
			}
			args.Amix = b
		case "amix_normalize":
			b, ok := val.(bool)
			if !ok {
				return configTypeErr(key, "boolean", val)
			}
			args.AmixNormalize = b
		case "astreams":
			*astreamsOut = val
			*astreamsSet = true
		case "web":
			b, ok := val.(bool)
			if !ok {
				return configTypeErr(key, "boolean", val)
			}
			args.Web = b
		case "port":
			n, ok := val.(float64)
			if !ok || n != float64(int(n)) {
				return configTypeErr(key, "integer", val)
			}
			args.Port = int(n)
		}
	}
	return nil
}

func configStringOrNumber(key string, val any) (string, error) {
	switch v := val.(type) {
	case string:
		return v, nil
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	default:
		return "", configTypeErr(key, "string or number", val)
	}
}

func configTypeErr(key, expected string, got any) error {
	return fmt.Errorf("config setting %q must be a %s, got %T (%v)", key, expected, got, got)
}

// closestMatch returns the candidate most similar to target, or "" if none is close enough.
func closestMatch(target string, candidates []string) string {
	best := ""
	bestDist := 0
	for _, candidate := range candidates {
		dist := levenshtein(target, candidate)
		maxLen := max(len(target), len(candidate))
		// Require at least 60% similarity, roughly matching Python's difflib cutoff.
		if float64(maxLen-dist)/float64(maxLen) >= 0.6 {
			if best == "" || dist < bestDist {
				best = candidate
				bestDist = dist
			}
		}
	}
	return best
}

func levenshtein(a, b string) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr := make([]int, len(b)+1)
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(curr[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		prev = curr
	}
	return prev[len(b)]
}
