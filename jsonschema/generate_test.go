package main

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/pb33f/go-yaml"
	"github.com/relychan/gocache/cacheconfig"
	"github.com/relychan/goutils"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestSchema_UpToDate(t *testing.T) {
	want, err := generate()
	if err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(outputFile)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, want) {
		t.Errorf("%s is outdated, run: go generate ./...", outputFile)
	}
}

// Comments are the reason why the schema is generated in this repository.
func TestSchema_Descriptions(t *testing.T) {
	data, err := os.ReadFile(outputFile)
	if err != nil {
		t.Fatal(err)
	}

	var schema struct {
		Definitions map[string]struct {
			Description string
			Properties  map[string]struct{ Description string }
		} `json:"$defs"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}

	for name, definition := range schema.Definitions {
		if definition.Description == "" {
			t.Errorf("%s does not have a description", name)
		}

		for key, property := range definition.Properties {
			if property.Description == "" {
				t.Errorf("%s.%s does not have a description", name, key)
			}
		}
	}
}

func compile(t *testing.T, ref string) *jsonschema.Schema {
	t.Helper()

	schema, err := jsonschema.NewCompiler().Compile(outputFile + ref)
	if err != nil {
		t.Fatal(err)
	}

	return schema
}

func validate(t *testing.T, schema *jsonschema.Schema, data []byte) error {
	t.Helper()

	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	return schema.Validate(value)
}

func TestSchema_Examples(t *testing.T) {
	for name, config := range map[string]interface{ Validate() error }{
		"cache.yaml":      new(cacheconfig.CacheConfig),
		"manager.yaml":    new(cacheconfig.CacheManagerConfig),
		"cloud-auth.yaml": new(cacheconfig.CacheManagerConfig),
	} {
		data, err := os.ReadFile("../testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}

		if err := yaml.Unmarshal(data, config); err != nil {
			t.Fatalf("%s: %s", name, err)
		}

		if err := config.Validate(); err != nil {
			t.Errorf("%s: %s", name, err)
		}

		var raw any
		if err := yaml.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}

		// The schema must accept both the file and the output of the marshaler.
		for source, value := range map[string]any{"file": raw, "marshaled": config} {
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}

			if err := validate(t, compile(t, ""), encoded); err != nil {
				t.Errorf("%s (%s): %s\n%s", name, source, err, encoded)
			}
		}
	}
}

func TestSchema_CacheConfig(t *testing.T) {
	schema := compile(t, "#/$defs/CacheConfig")

	for input, valid := range map[string]bool{
		`{"type":"memory"}`: true,
		`{"type":"redis","addresses":{"env":"A"},"keyPrefix":"a","tls":{}}`:                                            true,
		`{"type":"valkey","addresses":{"value":["a:1"]},"keyPrefix":"a"}`:                                              true,
		`{"type":"redis","addresses":{"env":"A"},"keyPrefix":"a","auth":{"gcp":{}}}`:                                   true,
		`{"type":"redis","addresses":{"env":"A"},"keyPrefix":"a","auth":{}}`:                                           false,
		`{"type":"redis","addresses":{"env":"A"},"keyPrefix":"a","tls":{},"auth":{"gcp":{},"azure":{}}}`:               false,
		`{"type":"redis","addresses":{"env":"A"},"keyPrefix":"a","username":{"value":"u"},"tls":{},"auth":{"aws":{}}}`: false,
		`{}`:                               false,
		`{"type":"unknown"}`:               false,
		`{"type":"redis","keyPrefix":"a"}`: false,
		`{"type":"redis","addresses":{"env":"A"}}`:                                        false,
		`{"type":"redis","addresses":{},"keyPrefix":"a"}`:                                 false,
		`{"type":"redis","addresses":{"env":"A"},"keyPrefix":""}`:                         false,
		`{"type":"redis","addresses":{"env":"A"},"keyPrefix":"a","db":-1}`:                false,
		`{"type":"redis","addresses":{"env":"A"},"keyPrefix":"a","sentinel":{}}`:          false,
		`{"type":"redis","addresses":{"env":"A"},"keyPrefix":"a","poolSize":-1}`:          false,
		`{"type":"valkey","addresses":{"env":"A"},"keyPrefix":"a","pipelineMultiplex":9}`: false,
	} {
		if err := validate(t, schema, []byte(input)); (err == nil) != valid {
			t.Errorf("schema: %s: got %v, want valid %t", input, err, valid)
		}

		var config cacheconfig.CacheConfig

		err := json.Unmarshal([]byte(input), &config)
		if err == nil {
			err = config.Validate()
		}

		if (err == nil) != valid {
			t.Errorf("config: %s: got %v, want valid %t", input, err, valid)
		}
	}

	// Fields of other stores and typos are ignored by the decoder, but editors should report them.
	for _, input := range []string{
		`{"type":"memory","keyPrefix":"a"}`,
		`{"type":"redis","addresses":{"env":"A"},"keyPrefix":"a","pipelineMultiplex":1}`,
	} {
		if err := validate(t, schema, []byte(input)); err == nil {
			t.Errorf("%s: expected an error for the unknown field", input)
		}
	}
}

// The pattern must accept the same strings as the parser.
func TestSchema_Duration(t *testing.T) {
	schema := compile(t, "#/$defs/CacheOptions")

	for _, input := range []string{
		"0", "0s", "200ms", "5m", "1h30m", "1d12h", "1y2w3d4h5m6s7ms", "90m",
		"", "5", "1.5h", "-1s", "1m1h", "1s1s", "5 m", "1us", "abc",
	} {
		_, parseErr := goutils.ParseDuration(input)

		data, err := json.Marshal(map[string]string{"ttl": input})
		if err != nil {
			t.Fatal(err)
		}

		if schemaErr := validate(t, schema, data); (schemaErr == nil) != (parseErr == nil) {
			t.Errorf("%q: schema error %v, parser error %v", input, schemaErr, parseErr)
		}
	}
}
