package sql

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"github.com/flanksource/sqlglot-go/sqlglot/access/analysis"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/flanksource/sqlglot-go/sqlglot"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// corpusEnv names an OIPA rules checkout. When set, every TYPE="SQL" element
// body and every OPERATION="FILLBY-SQL" body in its XML files is run through
// ExtractFacts, its [Name] placeholders read as bind variables.
const corpusEnv = "ARCH_UNIT_SQL_CORPUS"

const corpusTargetRate = 0.95

var _ = Describe("OIPA SQL corpus", Label("corpus"), func() {
	It("extracts data access from at least 95% of the SQL sites", func() {
		dir := os.Getenv(corpusEnv)
		if dir == "" {
			Skip("set " + corpusEnv + " to an OIPA rules checkout to run the corpus")
		}
		sites, err := collectCorpusSQL(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(sites).NotTo(BeEmpty())
		result := runCorpus(sites)
		GinkgoWriter.Print(result.report())
		Expect(result.siteRate()).To(BeNumerically(">=", corpusTargetRate), result.report())
	})
})

// collectCorpusSQL returns the SQL of every site, one entry per occurrence. A
// file that is not well-formed XML fails the run.
func collectCorpusSQL(dir string) ([]string, error) {
	var sites []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.EqualFold(filepath.Ext(path), ".xml") {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		found, err := sqlSites(xml.NewDecoder(bytes.NewReader(content)))
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		sites = append(sites, found...)
		return nil
	})
	return sites, err
}

// sqlSites reads the SQL bodies of one XML document: an element with
// TYPE="SQL" or OPERATION="FILLBY-SQL" contributes its own text, or the text
// of its <SqlServer> child when it carries per-database variants.
func sqlSites(decoder *xml.Decoder) ([]string, error) {
	var sites []string
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return sites, nil
		}
		if err != nil {
			return nil, err
		}
		start, ok := token.(xml.StartElement)
		if !ok || !isSQLElement(start) {
			continue
		}
		body, err := sqlBody(decoder)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(body) != "" {
			sites = append(sites, body)
		}
	}
}

func isSQLElement(start xml.StartElement) bool {
	for _, attr := range start.Attr {
		name, value := strings.ToUpper(attr.Name.Local), strings.ToUpper(strings.TrimSpace(attr.Value))
		if (name == "TYPE" && value == "SQL") || (name == "OPERATION" && value == "FILLBY-SQL") {
			return true
		}
	}
	return false
}

func sqlBody(decoder *xml.Decoder) (string, error) {
	var own, sqlServer strings.Builder
	depth, inSQLServer, hasVariants := 0, false, false
	for {
		token, err := decoder.Token()
		if err != nil {
			return "", err
		}
		switch t := token.(type) {
		case xml.StartElement:
			depth++
			hasVariants = true
			inSQLServer = depth == 1 && strings.EqualFold(t.Name.Local, "SqlServer")
		case xml.EndElement:
			if depth == 0 {
				if hasVariants {
					return sqlServer.String(), nil
				}
				return own.String(), nil
			}
			depth--
			inSQLServer = false
		case xml.CharData:
			if depth == 0 {
				own.Write(t)
			} else if inSQLServer {
				sqlServer.Write(t)
			}
		}
	}
}

type corpusFailure struct {
	sites    int
	distinct int
	examples []string
}

type corpusResult struct {
	sites, parsed, distinct, distinctParsed int
	// accessNothing counts the distinct snippets that parse and touch no
	// table, procedure or function.
	accessNothing int
	cpu, wall     time.Duration
	failures      map[string]*corpusFailure
	// functions counts the sites calling each sql:function, by name.
	functions map[string]int
}

// runCorpus extracts each distinct snippet once, sequentially and cold — no
// other spec extracts corpus text — and weights the outcome by the number of
// sites that carry it.
func runCorpus(sites []string) corpusResult {
	counts := map[string]int{}
	var order []string
	for _, sql := range sites {
		if counts[sql] == 0 {
			order = append(order, sql)
		}
		counts[sql]++
	}
	result := corpusResult{sites: len(sites), distinct: len(order), failures: map[string]*corpusFailure{}, functions: map[string]int{}}
	cpuStart, wallStart := processCPU(), time.Now()
	errs := make([]error, len(order))
	parsed := make([]SQLFacts, len(order))
	for i, sql := range order {
		parsed[i], errs[i] = ExtractFacts(sql, "sqlserver", WithPlaceholder(bracketPlaceholder))
	}
	result.cpu, result.wall = processCPU()-cpuStart, time.Since(wallStart)
	for i, sql := range order {
		if errs[i] == nil {
			result.parsed += counts[sql]
			result.distinctParsed++
			if len(parsed[i].Tables)+len(parsed[i].Procedures)+len(parsed[i].Functions) == 0 {
				result.accessNothing++
			}
			for _, name := range parsed[i].Functions {
				result.functions[name] += counts[sql]
			}
			continue
		}
		class := corpusFailureClass(errs[i])
		failure := result.failures[class]
		if failure == nil {
			failure = &corpusFailure{}
			result.failures[class] = failure
		}
		failure.sites += counts[sql]
		failure.distinct++
		if len(failure.examples) < 3 {
			failure.examples = append(failure.examples, strings.Join(strings.Fields(sql), " "))
		}
	}
	return result
}

func corpusFailureClass(err error) string {
	var unsupported *analysis.UnsupportedSQLError
	var parse *sqlglot.UnsupportedError
	var token *sqlglot.TokenError
	var access *AccessError
	switch {
	case errors.As(err, &unsupported):
		return "extract: " + unsupported.Error()
	case errors.As(err, &parse):
		return "parse: " + parse.Label()
	case errors.As(err, &token):
		return "token: " + token.Error()
	case errors.As(err, &access):
		return "access: " + access.Class
	}
	return "other: " + err.Error()
}

func processCPU() time.Duration {
	var usage syscall.Rusage
	Expect(syscall.Getrusage(syscall.RUSAGE_SELF, &usage)).To(Succeed())
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

func (r corpusResult) siteRate() float64 { return float64(r.parsed) / float64(r.sites) }

func (r corpusResult) report() string {
	var b strings.Builder
	fmt.Fprintf(&b, "SQL sites: %d parsed of %d (%.2f%%); distinct snippets: %d of %d (%.2f%%)\n",
		r.parsed, r.sites, 100*r.siteRate(), r.distinctParsed, r.distinct, 100*float64(r.distinctParsed)/float64(r.distinct))
	fmt.Fprintf(&b, "cold parse CPU %s, wall %s over %d distinct snippets: %s CPU per statement\n",
		r.cpu, r.wall, r.distinct, r.cpu/time.Duration(r.distinct))
	fmt.Fprintf(&b, "%d distinct snippets parse and access no table, procedure or function\n", r.accessNothing)
	names := make([]string, 0, len(r.functions))
	for name := range r.functions {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if r.functions[names[i]] != r.functions[names[j]] {
			return r.functions[names[i]] > r.functions[names[j]]
		}
		return names[i] < names[j]
	})
	fmt.Fprintf(&b, "sql:function calls: %d distinct names\n", len(names))
	for _, name := range names {
		fmt.Fprintf(&b, "%6d sites  %s\n", r.functions[name], name)
	}
	classes := make([]string, 0, len(r.failures))
	for class := range r.failures {
		classes = append(classes, class)
	}
	sort.Slice(classes, func(i, j int) bool { return r.failures[classes[i]].sites > r.failures[classes[j]].sites })
	for _, class := range classes {
		f := r.failures[class]
		fmt.Fprintf(&b, "%6d sites %5d distinct  %s\n", f.sites, f.distinct, class)
		for _, example := range f.examples {
			fmt.Fprintf(&b, "        e.g. %s\n", truncate(example, 240))
		}
	}
	return b.String()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
