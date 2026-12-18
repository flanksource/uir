package sql

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// scriptCorpusEnv names a directory of T-SQL scripts: stored procedure and
// function definitions, or deployment scripts of GO batches. When set, every
// file whose name matches scriptCorpusGlobEnv (*.sql when unset) is read with
// ExtractScript.
const (
	scriptCorpusEnv     = "ARCH_UNIT_SQL_SCRIPT_CORPUS"
	scriptCorpusGlobEnv = "ARCH_UNIT_SQL_SCRIPT_GLOB"
)

type scriptCorpusResult struct {
	scripts, statements, parsed int
	cpu, wall                   time.Duration
	failures                    map[string]*corpusFailure
}

var _ = Describe("T-SQL script corpus", Label("corpus"), func() {
	It("reads at least 95% of the statements of every script", func() {
		dir := os.Getenv(scriptCorpusEnv)
		if dir == "" {
			Skip("set " + scriptCorpusEnv + " to a directory of T-SQL scripts to run the corpus")
		}
		glob := os.Getenv(scriptCorpusGlobEnv)
		if glob == "" {
			glob = "*.sql"
		}
		scripts, err := collectScripts(dir, glob)
		Expect(err).NotTo(HaveOccurred())
		Expect(scripts).NotTo(BeEmpty(), "no script under %s matches %s", dir, glob)

		result := runScriptCorpus(scripts)
		GinkgoWriter.Print(result.report())
		Expect(float64(result.parsed)/float64(result.statements)).To(BeNumerically(">=", corpusTargetRate), result.report())
	})
})

func collectScripts(dir, glob string) ([]string, error) {
	var scripts []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if matched, err := filepath.Match(glob, d.Name()); err != nil || !matched {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scripts = append(scripts, string(content))
		return nil
	})
	return scripts, err
}

func runScriptCorpus(scripts []string) scriptCorpusResult {
	result := scriptCorpusResult{scripts: len(scripts), failures: map[string]*corpusFailure{}}
	cpuStart, wallStart := processCPU(), time.Now()
	for _, script := range scripts {
		statements, err := ExtractScript(script, "sqlserver")
		Expect(err).NotTo(HaveOccurred())
		for _, statement := range statements {
			result.statements++
			if statement.Err == nil {
				result.parsed++
				continue
			}
			class := corpusFailureClass(statement.Err)
			failure := result.failures[class]
			if failure == nil {
				failure = &corpusFailure{}
				result.failures[class] = failure
			}
			failure.sites++
			if len(failure.examples) < 3 {
				failure.examples = append(failure.examples, strings.Join(strings.Fields(statement.Text), " "))
			}
		}
	}
	result.cpu, result.wall = processCPU()-cpuStart, time.Since(wallStart)
	return result
}

func (r scriptCorpusResult) report() string {
	var b strings.Builder
	fmt.Fprintf(&b, "scripts %d, statements %d, read %d (%.2f%%); CPU %s, wall %s\n",
		r.scripts, r.statements, r.parsed, 100*float64(r.parsed)/float64(max(r.statements, 1)), r.cpu, r.wall)
	for class, failure := range r.failures {
		fmt.Fprintf(&b, "%6d statements  %s\n", failure.sites, class)
		for _, example := range failure.examples {
			fmt.Fprintf(&b, "        e.g. %s\n", truncate(example, 240))
		}
	}
	return b.String()
}
