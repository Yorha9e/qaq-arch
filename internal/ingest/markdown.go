package ingest

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/anchor"
	"github.com/Yorha9e/qaq-arch/internal/tenant"
)

// Entry 是规范化 Markdown 后的一条事实。
type Entry struct {
	ID           string
	Path         string
	Section      string
	BlockIdx     int
	Text         string
	QuotePrefix  string
	QuoteSuffix  string
	Scope        string
	ProjectID    string
	TenantID     string
	Status       string
	SourceType   string
	Version      int64
	SupersedesID string
	AliasOf      string
	ConflictWith []string
	SourceRef    string
	ContentHash  string
}

type markdownMetadata struct {
	Status       string
	SourceType   string
	Version      int64
	Scope        string
	ProjectID    string
	TenantID     string
	AliasOf      string
	ConflictWith []string
}

var headingPattern = regexp.MustCompile(`^(#{1,6})[ \t]+(.+?)[ \t]*#*[ \t]*$`)
var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// NormalizeMarkdown 解析 YAML frontmatter，并按标题与空行段落稳定切块。
func NormalizeMarkdown(path, content, scope, projectID, tenantID, sourceType string) ([]Entry, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("ingest: markdown path is required")
	}
	meta, body, err := parseFrontmatter(content)
	if err != nil {
		return nil, err
	}
	if meta.AliasOf != "" && !identifierPattern.MatchString(meta.AliasOf) {
		return nil, fmt.Errorf("ingest: invalid alias_of identifier %q", meta.AliasOf)
	}
	for _, targetID := range meta.ConflictWith {
		if !identifierPattern.MatchString(targetID) {
			return nil, fmt.Errorf("ingest: invalid conflict_with identifier %q", targetID)
		}
	}
	meta.ConflictWith = uniqueStrings(meta.ConflictWith)
	if meta.Scope != "" {
		if scope != "" && scope != meta.Scope {
			return nil, fmt.Errorf("ingest: frontmatter scope does not match request scope")
		}
		scope = meta.Scope
	}
	if meta.ProjectID != "" {
		if projectID != "" && projectID != meta.ProjectID {
			return nil, fmt.Errorf("ingest: frontmatter project_id does not match request project")
		}
		projectID = meta.ProjectID
	}
	if meta.TenantID != "" {
		if tenantID != "" && tenantID != meta.TenantID {
			return nil, fmt.Errorf("ingest: frontmatter tenant_id does not match request tenant")
		}
		tenantID = meta.TenantID
	}
	sourceType = strings.TrimSpace(sourceType)
	if meta.SourceType != "" {
		meta.SourceType = strings.TrimSpace(meta.SourceType)
		if sourceType != "" && sourceType != meta.SourceType {
			return nil, fmt.Errorf("ingest: frontmatter source_type does not match request source_type")
		}
		sourceType = meta.SourceType
	}
	if sourceType == "" {
		sourceType = "formal"
	}
	status := meta.Status
	if status == "" {
		status = "active"
	}
	switch status {
	case "active", "pending", "historical", "deprecated":
	default:
		return nil, fmt.Errorf("ingest: unsupported frontmatter status %q", status)
	}
	switch sourceType {
	case "formal", "project_doc", "meeting", "chat":
	default:
		return nil, fmt.Errorf("ingest: unsupported source_type %q", sourceType)
	}
	version := meta.Version
	if version == 0 {
		version = 1
	}
	blocks := splitMarkdownBlocks(body)
	entries := make([]Entry, 0, len(blocks))
	for _, block := range blocks {
		hash := ContentHashForTenant(tenantID, scope, projectID, path, block.section, block.index, block.text)
		id := EntryID(hash)
		quotePrefix, quoteSuffix := anchor.Fingerprint(block.text)
		entries = append(entries, Entry{
			ID:           id,
			Path:         path,
			Section:      block.section,
			BlockIdx:     block.index,
			Text:         block.text,
			QuotePrefix:  quotePrefix,
			QuoteSuffix:  quoteSuffix,
			Scope:        scope,
			ProjectID:    projectID,
			TenantID:     tenantID,
			Status:       status,
			SourceType:   sourceType,
			Version:      version,
			AliasOf:      meta.AliasOf,
			ConflictWith: append([]string(nil), meta.ConflictWith...),
			SourceRef:    SourceRef(path, block.section, block.index),
			ContentHash:  hash,
		})
	}
	return entries, nil
}

// ContentHash 计算 internal 租户的 legacy v1 内容哈希。
func ContentHash(scope, projectID, path, section string, blockIdx int, text string) string {
	return ContentHashForTenant(tenant.InternalTenantID, scope, projectID, path, section, blockIdx, text)
}

// ContentHashForTenant 按租户选择 v1/v2 内容哈希；internal 保持历史公式。
func ContentHashForTenant(tenantID, scope, projectID, path, section string, blockIdx int, text string) string {
	return tenant.ContentHash(tenantID, scope, projectID, path, section, blockIdx, text)
}

// EntryID 由 content_hash 派生稳定条目 ID。
func EntryID(contentHash string) string {
	return tenant.EntryID(contentHash)
}

// ChunkID 由条目 ID 派生稳定 chunk ID。
func ChunkID(entryID string) string {
	return tenant.ChunkID(entryID)
}

// SourceRef 返回 path#section~block 格式的稳定锚点。
func SourceRef(path, section string, blockIdx int) string {
	return path + "#" + section + "~" + strconv.Itoa(blockIdx)
}

type markdownBlock struct {
	section string
	index   int
	text    string
}

func splitMarkdownBlocks(body string) []markdownBlock {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	var blocks []markdownBlock
	var paragraph []string
	section := ""
	blockIndex := 0
	inFence := false
	fenceMarker := byte(0)
	fenceLength := 0
	flush := func() {
		text := strings.TrimSpace(strings.Join(paragraph, "\n"))
		if text != "" {
			blocks = append(blocks, markdownBlock{section: section, index: blockIndex, text: text})
			blockIndex++
		}
		paragraph = nil
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if marker, length, ok := fenceStart(trimmed); ok {
			if !inFence {
				inFence = true
				fenceMarker = marker
				fenceLength = length
				paragraph = append(paragraph, line)
				continue
			}
			if marker == fenceMarker && length >= fenceLength {
				inFence = false
				paragraph = append(paragraph, line)
				continue
			}
		}
		if inFence {
			paragraph = append(paragraph, line)
			continue
		}
		if match := headingPattern.FindStringSubmatch(trimmed); match != nil {
			flush()
			section = strings.TrimSpace(match[2])
			continue
		}
		if trimmed == "" {
			flush()
			continue
		}
		paragraph = append(paragraph, line)
	}
	flush()
	return blocks
}

func fenceStart(line string) (byte, int, bool) {
	if len(line) < 3 || (line[0] != '`' && line[0] != '~') {
		return 0, 0, false
	}
	marker := line[0]
	length := 0
	for length < len(line) && line[length] == marker {
		length++
	}
	return marker, length, length >= 3
}

func parseFrontmatter(content string) (markdownMetadata, string, error) {
	content = strings.TrimPrefix(content, "\ufeff")
	content = strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return markdownMetadata{}, content, nil
	}
	closing := -1
	for i := 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "---" || line == "..." {
			closing = i
			break
		}
	}
	if closing < 0 {
		return markdownMetadata{}, "", fmt.Errorf("ingest: unterminated YAML frontmatter")
	}
	meta, err := parseFrontmatterFields(strings.Join(lines[1:closing], "\n"))
	if err != nil {
		return markdownMetadata{}, "", err
	}
	return meta, strings.Join(lines[closing+1:], "\n"), nil
}

func parseFrontmatterFields(raw string) (markdownMetadata, error) {
	var meta markdownMetadata
	currentKey := ""
	for _, rawLine := range strings.Split(raw, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "- ") && currentKey == "conflict_with" {
			value, err := yamlScalar(strings.TrimSpace(strings.TrimPrefix(line, "- ")))
			if err != nil {
				return markdownMetadata{}, fmt.Errorf("ingest: frontmatter conflict_with: %w", err)
			}
			if value != "" {
				meta.ConflictWith = append(meta.ConflictWith, value)
			}
			continue
		}
		if strings.HasPrefix(rawLine, " ") || strings.HasPrefix(rawLine, "\t") {
			if currentKey != "" {
				continue
			}
		}
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			return markdownMetadata{}, fmt.Errorf("ingest: invalid YAML frontmatter line %q", line)
		}
		key := strings.ToLower(strings.TrimSpace(line[:colon]))
		value := strings.TrimSpace(line[colon+1:])
		currentKey = key
		if value == "" {
			continue
		}
		parsed, err := yamlScalar(value)
		if err != nil {
			return markdownMetadata{}, fmt.Errorf("ingest: frontmatter %s: %w", key, err)
		}
		switch key {
		case "status":
			meta.Status = parsed
		case "source_type":
			meta.SourceType = parsed
		case "scope":
			meta.Scope = parsed
		case "project_id":
			meta.ProjectID = parsed
		case "tenant_id":
			meta.TenantID = parsed
		case "alias_of":
			meta.AliasOf = parsed
		case "conflict_with":
			meta.ConflictWith = parseStringList(parsed)
		case "version":
			version, err := strconv.ParseInt(parsed, 10, 64)
			if err != nil || version <= 0 {
				return markdownMetadata{}, fmt.Errorf("ingest: frontmatter version must be a positive integer")
			}
			meta.Version = version
		}
	}
	return meta, nil
}

func parseStringList(value string) []string {
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "[")
	value = strings.TrimSuffix(value, "]")
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		part = strings.Trim(part, `"'`)
		if part != "" {
			result = append(result, part)
		}
	}
	return result
}

func yamlScalar(value string) (string, error) {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "\"") {
		out, err := strconv.Unquote(value)
		if err != nil {
			return "", err
		}
		return out, nil
	}
	if strings.HasPrefix(value, "'") {
		if len(value) < 2 || !strings.HasSuffix(value, "'") {
			return "", fmt.Errorf("unterminated quoted scalar")
		}
		return strings.ReplaceAll(value[1:len(value)-1], "''", "'"), nil
	}
	if index := strings.Index(value, " #"); index >= 0 {
		value = strings.TrimSpace(value[:index])
	}
	return value, nil
}
