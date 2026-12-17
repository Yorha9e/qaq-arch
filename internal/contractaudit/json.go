package contractaudit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func loadJSONFile(path string) (any, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	decoder := json.NewDecoder(file)
	decoder.UseNumber()
	var document any
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("multiple JSON values")
		}
		return nil, err
	}
	return document, nil
}

func loadJSONObject(path string) (map[string]any, error) {
	document, err := loadJSONFile(path)
	if err != nil {
		return nil, err
	}
	object, ok := document.(map[string]any)
	if !ok {
		return nil, errors.New("JSON document must be an object")
	}
	return object, nil
}

type refResolver struct {
	root  string
	cache map[string]any
}

func newRefResolver(root string) *refResolver {
	return &refResolver{root: root, cache: make(map[string]any)}
}

func (r *refResolver) load(path string) (any, error) {
	path = filepath.Clean(path)
	if document, ok := r.cache[path]; ok {
		return document, nil
	}
	document, err := loadJSONFile(path)
	if err != nil {
		return nil, err
	}
	r.cache[path] = document
	return document, nil
}

func (r *refResolver) resolveURL(baseURL, reference string) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("parse base URL %q: %w", baseURL, err)
	}
	ref, err := url.Parse(reference)
	if err != nil {
		return "", fmt.Errorf("parse reference %q: %w", reference, err)
	}
	resolved := base.ResolveReference(ref)
	if resolved.Scheme != "file" {
		return "", fmt.Errorf("reference %q from %q is not local", reference, baseURL)
	}
	return resolved.String(), nil
}

func (r *refResolver) resolve(baseURL, reference string) (any, string, error) {
	resolvedURL, err := r.resolveURL(baseURL, reference)
	if err != nil {
		return nil, "", err
	}
	resolved, err := url.Parse(resolvedURL)
	if err != nil {
		return nil, "", fmt.Errorf("parse resolved reference %q: %w", resolvedURL, err)
	}
	path, err := filePathFromURL(resolved)
	if err != nil {
		return nil, "", err
	}
	if !pathWithinRoot(r.root, path) {
		return nil, "", fmt.Errorf("reference %q escapes audit root %q", reference, r.root)
	}
	document, err := r.load(path)
	if err != nil {
		return nil, "", fmt.Errorf("load reference %q: %w", reference, err)
	}
	if resolved.Fragment != "" {
		document, err = resolveJSONFragment(document, resolved.Fragment)
		if err != nil {
			return nil, "", fmt.Errorf("resolve reference %q: %w", reference, err)
		}
	}
	return document, path, nil
}

func fileURL(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	slashed := filepath.ToSlash(absolute)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

func filePathFromURL(file *url.URL) (string, error) {
	if file.Scheme != "file" {
		return "", fmt.Errorf("URL %q is not a file URL", file.String())
	}
	if file.Host != "" && file.Host != "localhost" {
		return "", fmt.Errorf("file URL %q has a non-local host", file.String())
	}
	path := file.Path
	if len(path) >= 3 && path[0] == '/' && path[2] == ':' {
		path = path[1:]
	}
	if path == "" {
		return "", errors.New("file URL has no path")
	}
	return filepath.Clean(filepath.FromSlash(path)), nil
}

func pathWithinRoot(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(relative) {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func resolveJSONFragment(document any, fragment string) (any, error) {
	if fragment == "" {
		return document, nil
	}
	if strings.HasPrefix(fragment, "/") {
		current := document
		for _, rawToken := range strings.Split(fragment[1:], "/") {
			token := strings.ReplaceAll(strings.ReplaceAll(rawToken, "~1", "/"), "~0", "~")
			switch value := current.(type) {
			case map[string]any:
				var ok bool
				current, ok = value[token]
				if !ok {
					return nil, fmt.Errorf("JSON pointer token %q not found", token)
				}
			case []any:
				index, err := strconv.Atoi(token)
				if err != nil || index < 0 || index >= len(value) {
					return nil, fmt.Errorf("invalid array index %q", token)
				}
				current = value[index]
			default:
				return nil, fmt.Errorf("JSON pointer token %q traverses a scalar", token)
			}
		}
		return current, nil
	}

	var anchorValue any
	var findAnchor func(any) bool
	findAnchor = func(node any) bool {
		switch value := node.(type) {
		case map[string]any:
			if value["$anchor"] == fragment || value["$dynamicAnchor"] == fragment {
				anchorValue = value
				return true
			}
			for _, child := range value {
				if findAnchor(child) {
					return true
				}
			}
		case []any:
			for _, child := range value {
				if findAnchor(child) {
					return true
				}
			}
		}
		return false
	}
	if findAnchor(document) {
		return anchorValue, nil
	}
	return nil, fmt.Errorf("anchor %q not found", fragment)
}

func auditJSONSchemas(root string, resolver *refResolver) (map[string]map[string]any, []string, int, error) {
	schemaDir := filepath.Join(root, "api", "schemas")
	var files []string
	if err := filepath.WalkDir(schemaDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() && strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		return nil, nil, 0, fmt.Errorf("read schema directory: %w", err)
	}
	if len(files) == 0 {
		return nil, nil, 0, fmt.Errorf("no JSON schemas found under %s", schemaDir)
	}
	sort.Strings(files)

	documents := make(map[string]map[string]any, len(files))
	relativeFiles := make([]string, 0, len(files))
	compiler := jsonschema.NewCompiler()
	var failures []error

	for _, file := range files {
		document, err := loadJSONObject(file)
		if err != nil {
			failures = append(failures, fmt.Errorf("load %s: %w", file, err))
			continue
		}
		relative, err := filepath.Rel(schemaDir, file)
		if err != nil {
			failures = append(failures, fmt.Errorf("resolve schema path %s: %w", file, err))
			continue
		}
		relative = filepath.ToSlash(relative)
		documents[relative] = document
		relativeFiles = append(relativeFiles, filepath.ToSlash(filepath.Join("api", "schemas", relative)))
		if err := compiler.AddResource(fileURL(file), document); err != nil {
			failures = append(failures, fmt.Errorf("register %s: %w", file, err))
		}
	}

	refCount := 0
	for _, file := range files {
		relative, err := filepath.Rel(schemaDir, file)
		if err != nil {
			continue
		}
		document, ok := documents[filepath.ToSlash(relative)]
		if !ok {
			continue
		}
		count, err := checkLocalRefs(resolver, file, document)
		refCount += count
		if err != nil {
			failures = append(failures, fmt.Errorf("check refs in %s: %w", file, err))
		}
	}

	for _, file := range files {
		relative, err := filepath.Rel(schemaDir, file)
		if err != nil {
			continue
		}
		if _, ok := documents[filepath.ToSlash(relative)]; !ok {
			continue
		}
		if _, err := compiler.Compile(fileURL(file)); err != nil {
			failures = append(failures, fmt.Errorf("compile %s: %w", file, err))
		}
	}

	return documents, relativeFiles, refCount, errors.Join(failures...)
}

func checkLocalRefs(resolver *refResolver, file string, document any) (int, error) {
	count := 0
	var failures []string
	var walk func(any, string)
	walk = func(node any, baseURL string) {
		switch value := node.(type) {
		case map[string]any:
			if id, ok := value["$id"].(string); ok {
				resolved, err := resolver.resolveURL(baseURL, id)
				if err != nil {
					failures = append(failures, err.Error())
				} else {
					baseURL = resolved
				}
			}
			for _, keyword := range []string{"$ref", "$dynamicRef"} {
				reference, ok := value[keyword].(string)
				if !ok {
					continue
				}
				count++
				if _, _, err := resolver.resolve(baseURL, reference); err != nil {
					failures = append(failures, fmt.Sprintf("%s %q: %v", keyword, reference, err))
				}
			}
			for _, child := range value {
				walk(child, baseURL)
			}
		case []any:
			for _, child := range value {
				walk(child, baseURL)
			}
		}
	}
	walk(document, fileURL(file))
	if len(failures) != 0 {
		return count, errors.New(strings.Join(failures, "; "))
	}
	return count, nil
}
