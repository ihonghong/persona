package deepseekspeech

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var placeholderPattern = regexp.MustCompile(`\{(\w+)\}`)

func flattenLocale(prefix string, value any, out map[string]string) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			next := key
			if prefix != "" {
				next = prefix + "." + key
			}
			flattenLocale(next, child, out)
		}
	case string:
		out[prefix] = v
	default:
		out[prefix] = fmt.Sprint(v)
	}
}

func localeFlat(t *testing.T, path string) map[string]string {
	t.Helper()
	var raw any
	if err := json.Unmarshal(resource(path), &raw); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	out := map[string]string{}
	flattenLocale("", raw, out)
	return out
}

func placeholders(text string) []string {
	var out []string
	for _, m := range placeholderPattern.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	slices.Sort(out)
	return out
}

// Every extension locale file (settings labels and status text) ships the same key set, with non-empty text and the
// same placeholders in en, zh-Hans and ja.
func TestLocalesHaveTheSameKeys(t *testing.T) {
	langs := []string{"en", "zh-Hans", "ja"}
	for _, pattern := range []string{"locales/%s.json", "locales/messages/%s.json"} {
		flats := map[string]map[string]string{}
		for _, lang := range langs {
			flats[lang] = localeFlat(t, fmt.Sprintf(pattern, lang))
		}
		src := flats["en"]
		for _, lang := range langs[1:] {
			got := flats[lang]
			for key, text := range src {
				other, ok := got[key]
				if !ok {
					t.Errorf("%s: missing %s", fmt.Sprintf(pattern, lang), key)
					continue
				}
				if strings.TrimSpace(other) == "" {
					t.Errorf("%s: %s is empty", fmt.Sprintf(pattern, lang), key)
				}
				if !slices.Equal(placeholders(other), placeholders(text)) {
					t.Errorf("%s: %s placeholders %v, en has %v", fmt.Sprintf(pattern, lang), key, placeholders(other), placeholders(text))
				}
			}
			for key := range got {
				if _, ok := src[key]; !ok {
					t.Errorf("%s: %s is not in en", fmt.Sprintf(pattern, lang), key)
				}
			}
		}
		for key, text := range src {
			if strings.TrimSpace(text) == "" {
				t.Errorf("en: %s is empty", key)
			}
		}
	}
}

// Every manifest setting, secret and UI title has non-empty text in all three locales.
func TestManifestSettingsHaveAllLocaleTexts(t *testing.T) {
	var manifest map[string]any
	if err := json.Unmarshal(Manifest, &manifest); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	langs := []string{"en", "zh-Hans", "ja"}
	flats := map[string]map[string]string{}
	for _, lang := range langs {
		flats[lang] = localeFlat(t, "locales/"+lang+".json")
	}
	require := func(key string) {
		t.Helper()
		for _, lang := range langs {
			if strings.TrimSpace(flats[lang][key]) == "" {
				t.Errorf("%s: missing or empty %s", lang, key)
			}
		}
	}
	require("name")
	require("description")

	properties, _ := manifest["configuration"].(map[string]any)["properties"].(map[string]any)
	var checkProperties func(prefix string, props map[string]any)
	checkProperties = func(prefix string, props map[string]any) {
		for name, raw := range props {
			field, _ := raw.(map[string]any)
			base := prefix + "." + name
			if _, ok := field["title"].(string); ok {
				require(base + ".title")
			}
			if _, ok := field["description"].(string); ok {
				require(base + ".description")
			}
			if options, ok := field["oneOf"].([]any); ok {
				for _, rawOption := range options {
					if option, ok := rawOption.(map[string]any); ok {
						if constant, ok := option["const"].(string); ok {
							require(base + ".choices." + constant)
						}
					}
				}
			}
			if nested, ok := field["properties"].(map[string]any); ok {
				checkProperties(base+".properties", nested)
			}
		}
	}
	checkProperties("configuration", properties)

	for _, raw := range manifest["secrets"].([]any) {
		secret := raw.(map[string]any)
		name, _ := secret["name"].(string)
		require("secrets." + name + ".title")
		require("secrets." + name + ".description")
	}
	contributes, _ := manifest["contributes"].(map[string]any)
	for _, raw := range contributes["ui"].([]any) {
		item := raw.(map[string]any)
		id, _ := item["id"].(string)
		require("ui." + id)
	}
}
