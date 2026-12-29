// Package main generates the JSON schema of cache configs.
package main

//go:generate go run .

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/invopop/jsonschema"
	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/memorycache"
	"github.com/relychan/gocache/cache/rediscache"
	"github.com/relychan/gocache/cache/valkeycache"
	"github.com/relychan/gocache/cacheconfig"
	"github.com/relychan/goutils"
)

const (
	outputFile = "gocache.schema.json"
	modulePath = "github.com/relychan/gocache/"
	refPrefix  = "#/$defs/"
)

func main() {
	schemaBytes, err := generate()
	if err != nil {
		panic(fmt.Errorf("failed to generate jsonschema: %w", err))
	}

	err = os.WriteFile(outputFile, schemaBytes, 0o644) //nolint:gosec
	if err != nil {
		panic(fmt.Errorf("failed to write jsonschema: %w", err))
	}
}

// generate must be run in the directory of this package to read comments of the source code.
func generate() ([]byte, error) {
	reflector := &jsonschema.Reflector{
		Anonymous: true,
		Mapper:    mapType,
	}

	for _, name := range []string{
		"cacheconfig", "cachemanager",
		"cache/memorycache", "cache/rediscache", "cache/remotecache", "cache/valkeycache",
	} {
		err := reflector.AddGoComments(
			modulePath+"jsonschema",
			"../"+name,
			jsonschema.WithFullComment(),
		)
		if err != nil {
			return nil, err
		}
	}

	err := addRootComments(reflector)
	if err != nil {
		return nil, err
	}

	// Lines are wrapped in the source code only.
	for key, comment := range reflector.CommentMap {
		reflector.CommentMap[key] = strings.ReplaceAll(comment, "\n", " ")
	}

	definitions := jsonschema.Definitions{}

	for _, value := range []any{gocache.CacheOptions{}, cacheconfig.CacheManagerConfig{}} {
		addDefinitions(definitions, reflector.Reflect(value))
	}

	stores := make([]*jsonschema.Schema, 0, 3)

	for _, config := range []gocache.CacheConfig{
		memorycache.MemoryCacheConfig{},
		rediscache.RedisCacheConfig{},
		valkeycache.ValkeyCacheConfig{},
	} {
		addDefinitions(definitions, reflector.Reflect(config))

		name := reflect.TypeOf(config).Name()
		definition := definitions[name]
		definition.Properties.Set("type", &jsonschema.Schema{
			Type:        "string",
			Description: "Type of the cache store",
			Enum:        []any{config.Type()},
		})
		definition.Required = append([]string{"type"}, definition.Required...)

		stores = append(stores, &jsonschema.Schema{Ref: refPrefix + name})
	}

	describeEnvTypes(definitions)

	definitions["CacheConfig"] = &jsonschema.Schema{
		Description: "Configuration of a cache store. The type field decides which store is used",
		OneOf:       stores,
	}

	return json.MarshalIndent(&jsonschema.Schema{
		Version:     jsonschema.Version,
		Title:       "gocache",
		Description: "Configuration of either a cache store or a cache manager",
		OneOf: []*jsonschema.Schema{
			{Ref: refPrefix + "CacheConfig"},
			{Ref: refPrefix + "CacheManagerConfig"},
		},
		Definitions: definitions,
	}, "", "  ")
}

// addRootComments reads comments of the root package only. AddGoComments always walks into subdirectories,
// so its keys are replaced by the ones that match the import path.
func addRootComments(reflector *jsonschema.Reflector) error {
	root := &jsonschema.Reflector{}

	err := root.AddGoComments(modulePath+"jsonschema", "..", jsonschema.WithFullComment())
	if err != nil {
		return err
	}

	for key, comment := range root.CommentMap {
		if strings.HasPrefix(key, strings.TrimSuffix(modulePath, "/")+".") {
			reflector.CommentMap[key] = comment
		}
	}

	return nil
}

func addDefinitions(definitions jsonschema.Definitions, schema *jsonschema.Schema) {
	for name, definition := range schema.Definitions {
		if _, ok := definitions[name]; !ok {
			definitions[name] = definition
		}
	}
}

// describeEnvTypes documents types of goenvconf, which do not have comments in this repository.
func describeEnvTypes(definitions jsonschema.Definitions) {
	for name, definition := range definitions {
		if !strings.HasPrefix(name, "Env") {
			continue
		}

		definition.Description = "Either a literal value or a reference to an environment variable"
		definition.AnyOf = []*jsonschema.Schema{
			{Title: "value", Required: []string{"value"}},
			{Title: "env", Required: []string{"env"}},
		}

		for key, description := range map[string]string{
			"value": "Literal value. It is the default value if the environment variable is not set",
			"env":   "Name of the environment variable",
		} {
			property, ok := definition.Properties.Get(key)
			if ok {
				property.Description = description
			}
		}
	}
}

func mapType(t reflect.Type) *jsonschema.Schema {
	switch t {
	case reflect.TypeFor[goutils.Duration]():
		// It is not a shared definition, because patterns in other schemas do not support all units.
		return &jsonschema.Schema{
			Type:      "string",
			MinLength: new(uint64(1)),
			Pattern:   `^(0|([0-9]+y)?([0-9]+w)?([0-9]+d)?([0-9]+h)?([0-9]+m)?([0-9]+s)?([0-9]+ms)?)$`,
		}
	case reflect.TypeFor[cacheconfig.CacheConfig]():
		return &jsonschema.Schema{Ref: refPrefix + "CacheConfig"}
	default:
		return nil
	}
}
