// Package testresults reads test result files (NUnit 3 XML from Unity, TRX from dotnet test) into one model.
package testresults

import (
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Outcome of one test.
type Outcome string

const (
	Passed  Outcome = "passed"
	Failed  Outcome = "failed"
	Skipped Outcome = "skipped"
)

// Case is one test.
type Case struct {
	FullName string
	Assembly string
	Outcome  Outcome
	Duration time.Duration
	Message  string
	Stack    string
}

// Run is a parsed result file.
type Run struct {
	Cases    []Case
	Duration time.Duration
}

// Counts returns passed, failed and skipped totals.
func (r Run) Counts() (passed, failed, skipped int) {
	for _, c := range r.Cases {
		switch c.Outcome {
		case Passed:
			passed++
		case Failed:
			failed++
		default:
			skipped++
		}
	}
	return
}

// Failures returns only the failed cases.
func (r Run) Failures() []Case {
	var out []Case
	for _, c := range r.Cases {
		if c.Outcome == Failed {
			out = append(out, c)
		}
	}
	return out
}

// ParseNUnitFile reads an NUnit 3 result file.
func ParseNUnitFile(path string) (Run, error) {
	f, err := os.Open(path)
	if err != nil {
		return Run{}, err
	}
	defer f.Close()
	return ParseNUnit(f)
}

// ParseNUnit reads NUnit 3 XML, as Unity's -runTests writes it.
func ParseNUnit(r io.Reader) (Run, error) {
	dec := xml.NewDecoder(r)
	var run Run
	var suites []string // assembly name per open test-suite ("" when the suite is not an assembly)
	var cur *Case
	var inFailure, inReason bool
	var field string // "message" or "stack-trace" while inside one
	var text strings.Builder

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return run, fmt.Errorf("nunit xml: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "test-run":
				run.Duration = seconds(attr(t, "duration"))
			case "test-suite":
				name := ""
				if attr(t, "type") == "Assembly" {
					name = assemblyName(attr(t, "name"))
				}
				suites = append(suites, name)
			case "test-case":
				cur = &Case{
					FullName: attr(t, "fullname"),
					Assembly: nearestAssembly(suites),
					Outcome:  nunitOutcome(attr(t, "result")),
					Duration: seconds(attr(t, "duration")),
				}
				if cur.FullName == "" {
					cur.FullName = attr(t, "name")
				}
			case "failure":
				inFailure = true
			case "reason":
				inReason = true
			case "message", "stack-trace":
				if cur != nil && (inFailure || inReason) {
					field = t.Name.Local
					text.Reset()
				}
			}
		case xml.CharData:
			if field != "" {
				text.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "test-suite":
				if len(suites) > 0 {
					suites = suites[:len(suites)-1]
				}
			case "test-case":
				if cur != nil {
					run.Cases = append(run.Cases, *cur)
					cur = nil
				}
			case "failure":
				inFailure = false
			case "reason":
				inReason = false
			case "message", "stack-trace":
				if field == t.Name.Local && cur != nil {
					v := strings.TrimSpace(text.String())
					if field == "message" {
						cur.Message = v
					} else {
						cur.Stack = v
					}
				}
				field = ""
			}
		}
	}
	return run, nil
}

// ParseTRXFile reads a TRX file written by dotnet test --logger trx.
func ParseTRXFile(path string) (Run, error) {
	f, err := os.Open(path)
	if err != nil {
		return Run{}, err
	}
	defer f.Close()
	return ParseTRX(f)
}

type trxDoc struct {
	Times struct {
		Start  string `xml:"start,attr"`
		Finish string `xml:"finish,attr"`
	} `xml:"Times"`
	Results []struct {
		TestID   string `xml:"testId,attr"`
		TestName string `xml:"testName,attr"`
		Outcome  string `xml:"outcome,attr"`
		Duration string `xml:"duration,attr"`
		Message  string `xml:"Output>ErrorInfo>Message"`
		Stack    string `xml:"Output>ErrorInfo>StackTrace"`
	} `xml:"Results>UnitTestResult"`
	Definitions []struct {
		ID      string `xml:"id,attr"`
		Storage string `xml:"storage,attr"`
		Method  struct {
			ClassName string `xml:"className,attr"`
			Name      string `xml:"name,attr"`
		} `xml:"TestMethod"`
	} `xml:"TestDefinitions>UnitTest"`
}

// ParseTRX reads TRX XML.
func ParseTRX(r io.Reader) (Run, error) {
	var doc trxDoc
	if err := xml.NewDecoder(r).Decode(&doc); err != nil {
		return Run{}, fmt.Errorf("trx: %w", err)
	}
	type def struct{ full, asm string }
	defs := map[string]def{}
	for _, d := range doc.Definitions {
		full := d.Method.Name
		if d.Method.ClassName != "" {
			full = d.Method.ClassName + "." + d.Method.Name
		}
		defs[d.ID] = def{full, assemblyName(d.Storage)}
	}
	var run Run
	for _, res := range doc.Results {
		d := defs[res.TestID]
		name := d.full
		if name == "" {
			name = res.TestName
		}
		c := Case{
			FullName: name,
			Assembly: d.asm,
			Duration: trxDuration(res.Duration),
			Message:  strings.TrimSpace(res.Message),
			Stack:    strings.TrimSpace(res.Stack),
		}
		switch res.Outcome {
		case "Passed":
			c.Outcome = Passed
		case "Failed", "Error", "Timeout", "Aborted":
			c.Outcome = Failed
		default:
			c.Outcome = Skipped
		}
		run.Cases = append(run.Cases, c)
	}
	start, err1 := time.Parse(time.RFC3339Nano, doc.Times.Start)
	finish, err2 := time.Parse(time.RFC3339Nano, doc.Times.Finish)
	if err1 == nil && err2 == nil {
		run.Duration = finish.Sub(start)
	}
	return run, nil
}

func attr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func nearestAssembly(suites []string) string {
	for i := len(suites) - 1; i >= 0; i-- {
		if suites[i] != "" {
			return suites[i]
		}
	}
	return ""
}

// assemblyName turns "C:/x/My.Tests.dll" into "My.Tests".
func assemblyName(s string) string {
	s = filepath.Base(strings.ReplaceAll(s, "\\", "/"))
	return strings.TrimSuffix(s, ".dll")
}

func nunitOutcome(s string) Outcome {
	switch s {
	case "Passed":
		return Passed
	case "Failed":
		return Failed
	default: // Skipped, Inconclusive, Ignored
		return Skipped
	}
}

func seconds(s string) time.Duration {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return time.Duration(f * float64(time.Second))
}

// trxDuration parses "hh:mm:ss.fffffff".
func trxDuration(s string) time.Duration {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return 0
	}
	h, _ := strconv.Atoi(parts[0])
	m, _ := strconv.Atoi(parts[1])
	sec, _ := strconv.ParseFloat(parts[2], 64)
	return time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(sec*float64(time.Second))
}
