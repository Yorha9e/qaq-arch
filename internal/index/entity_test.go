package index

import (
	"math/rand"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

var entityRegexesReference = []*regexp.Regexp{
	regexp.MustCompile(`[a-z]+[A-Z][A-Za-z0-9]*`),
	regexp.MustCompile(`[a-z0-9]+(?:_[a-z0-9]+)+`),
	regexp.MustCompile(`[A-Za-z0-9]+(?:-[A-Za-z0-9]+)+`),
	regexp.MustCompile(`\d+\.\d+(?:\.\d+)*`),
	regexp.MustCompile(`[A-Z]{2,}`),
	regexp.MustCompile(`[A-Za-z0-9]*\d[A-Za-z0-9_.\-]*`),
}

func extractEntitiesReference(text string) map[string]bool {
	set := make(map[string]bool)
	for _, re := range entityRegexesReference {
		for _, match := range re.FindAllString(text, -1) {
			if entity := strings.ToLower(match); entity != "" {
				set[entity] = true
			}
		}
	}
	return set
}

func TestExtractEntitiesMatchesSixRegexReference(t *testing.T) {
	samples := []string{
		"",
		"getUserName 返回",
		"user_id 字段",
		"rate-limit 限流",
		"升级到 1.2.3 版",
		"RTO 与 HTTP",
		"bge-m3 模型",
		"超时 60 秒",
		"构建命令发布",
		"SOC2 认证 max_tokens=null",
		"a.b.c d_e-f g1 1.2 3. ABCdef 9x",
		"中文fooBar。user_id，rate-limit；1.2.3",
	}
	alphabet := []string{
		"a", "b", "Z", "Q", "0", "1", "9", "_", "-", ".", " ", "\n", "，", "。",
		"构", "建", "审", "核", "规", "则", "发", "布", "流", "程", "灾", "备",
	}
	rng := rand.New(rand.NewSource(20240918))
	for i := 0; i < 20000; i++ {
		var text strings.Builder
		for n := rng.Intn(41); n > 0; n-- {
			text.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		samples = append(samples, text.String())
	}
	for _, sample := range samples {
		got := extractEntities(sample)
		want := extractEntitiesReference(sample)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("extractEntities(%q) = %v, reference = %v", sample, got, want)
		}
	}
}
