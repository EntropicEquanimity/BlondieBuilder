package testresults

import (
	"strings"
	"testing"
	"time"
)

const nunitSample = `<?xml version="1.0" encoding="utf-8"?>
<test-run id="2" testcasecount="3" result="Failed" total="3" passed="1" failed="1" skipped="1" duration="1.5">
  <test-suite type="TestSuite" name="Project">
    <test-suite type="Assembly" name="C:/proj/Library/ScriptAssemblies/Game.Tests.EditMode.dll">
      <test-suite type="TestFixture" name="MathTests">
        <test-case name="Adds" fullname="Game.Tests.MathTests.Adds" result="Passed" duration="0.25" />
        <test-case name="Divides" fullname="Game.Tests.MathTests.Divides" result="Failed" duration="0.5">
          <failure>
            <message><![CDATA[Expected 2 but was 3]]></message>
            <stack-trace><![CDATA[at Game.Tests.MathTests.Divides () [0x00001] in MathTests.cs:12]]></stack-trace>
          </failure>
        </test-case>
        <test-case name="Later" fullname="Game.Tests.MathTests.Later" result="Skipped" duration="0">
          <reason><message><![CDATA[Not ready]]></message></reason>
        </test-case>
      </test-suite>
    </test-suite>
  </test-suite>
</test-run>`

func TestParseNUnit(t *testing.T) {
	run, err := ParseNUnit(strings.NewReader(nunitSample))
	if err != nil {
		t.Fatal(err)
	}
	p, f, s := run.Counts()
	if p != 1 || f != 1 || s != 1 {
		t.Fatalf("counts = %d/%d/%d, want 1/1/1", p, f, s)
	}
	fail := run.Failures()[0]
	if fail.Assembly != "Game.Tests.EditMode" {
		t.Errorf("assembly = %q", fail.Assembly)
	}
	if fail.Message != "Expected 2 but was 3" || !strings.Contains(fail.Stack, "MathTests.cs:12") {
		t.Errorf("failure = %+v", fail)
	}
	if run.Cases[2].Message != "Not ready" {
		t.Errorf("skip reason = %q", run.Cases[2].Message)
	}
	if run.Duration != 1500*time.Millisecond {
		t.Errorf("duration = %v", run.Duration)
	}
}

const trxSample = `<?xml version="1.0" encoding="utf-8"?>
<TestRun xmlns="http://microsoft.com/schemas/VisualStudio/TeamTest/2010">
  <Times start="2026-12-02T10:00:00.0000000+08:00" finish="2026-12-02T10:00:02.0000000+08:00" />
  <Results>
    <UnitTestResult testId="a" testName="Adds" outcome="Passed" duration="00:00:00.1000000" />
    <UnitTestResult testId="b" testName="Breaks" outcome="Failed" duration="00:00:01.5000000">
      <Output><ErrorInfo><Message>boom</Message><StackTrace>at X.Breaks()</StackTrace></ErrorInfo></Output>
    </UnitTestResult>
    <UnitTestResult testId="c" testName="Off" outcome="NotExecuted" duration="00:00:00" />
  </Results>
  <TestDefinitions>
    <UnitTest id="a" storage="d:\x\bin\Game.Pure.Tests.dll"><TestMethod className="Game.PureTests" name="Adds" /></UnitTest>
    <UnitTest id="b" storage="d:\x\bin\Game.Pure.Tests.dll"><TestMethod className="Game.PureTests" name="Breaks" /></UnitTest>
    <UnitTest id="c" storage="d:\x\bin\Game.Pure.Tests.dll"><TestMethod className="Game.PureTests" name="Off" /></UnitTest>
  </TestDefinitions>
</TestRun>`

func TestParseTRX(t *testing.T) {
	run, err := ParseTRX(strings.NewReader(trxSample))
	if err != nil {
		t.Fatal(err)
	}
	p, f, s := run.Counts()
	if p != 1 || f != 1 || s != 1 {
		t.Fatalf("counts = %d/%d/%d", p, f, s)
	}
	fail := run.Failures()[0]
	if fail.FullName != "Game.PureTests.Breaks" || fail.Assembly != "Game.Pure.Tests" || fail.Message != "boom" {
		t.Errorf("failure = %+v", fail)
	}
	if fail.Duration != 1500*time.Millisecond {
		t.Errorf("duration = %v", fail.Duration)
	}
	if run.Duration != 2*time.Second {
		t.Errorf("run duration = %v", run.Duration)
	}
}
