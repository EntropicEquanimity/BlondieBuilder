package digest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const unityLog = `Initialize engine version: 6000.6.3f1
memorysetup-bucket-allocator-granularity=16
Assets/Scripts/Player.cs(42,13): error CS0103: The name 'speeed' does not exist in the current context
Assets/Scripts/Player.cs(42,13): error CS0103: The name 'speeed' does not exist in the current context
Assets/Scripts/Enemy.cs(7,1): error CS1002: ; expected
Assets/Scripts/Enemy.cs(9,5): warning CS0168: The variable 'e' is declared but never used
Assets/Scripts/Enemy.cs(9,5): warning CS0168: The variable 'e' is declared but never used
Scripts have compiler errors.
Build Finished, Result: Failure.
0 errors
`

func TestAnalyzeUnityLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.txt")
	os.WriteFile(path, []byte(unityLog), 0o644)
	d, err := Analyze(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Errors) != 2 {
		t.Fatalf("errors = %+v", d.Errors)
	}
	e := d.Errors[0]
	if e.File != "Assets/Scripts/Player.cs" || e.Line != 42 || e.Code != "CS0103" || e.Count != 2 || !strings.Contains(e.Message, "speeed") {
		t.Fatalf("first error = %+v", e)
	}
	if d.Errors[1].Count != 0 {
		t.Fatalf("a single error should not show a count: %+v", d.Errors[1])
	}
	if d.Warnings != 1 {
		t.Fatalf("warnings = %d", d.Warnings)
	}
	if d.FirstError != "Scripts have compiler errors." {
		t.Fatalf("first error line = %q", d.FirstError)
	}
}

func TestTestLocation(t *testing.T) {
	mono := `at NUnit.Framework.Assert.AreEqual (System.Object expected, System.Object actual) [0x00000] in /Users/bokken/build/output/nunit/Assert.cs:10
at Game.Tests.MathTests.Divides () [0x00001] in D:\work\game\Assets\Tests\MathTests.cs:12
at UnityEngine.TestTools.TestEnumerator+<Execute>d__6.MoveNext () [0x00038] in .\Library\PackageCache\com.unity.test-framework\UnityEngine.TestRunner\TestEnumerator.cs:36`
	loc := TestLocation(mono, `D:\work\game`)
	if loc == nil || loc.File != "Assets/Tests/MathTests.cs" || loc.Line != 12 {
		t.Fatalf("mono location = %+v", loc)
	}
	dotnet := `   at Game.PureTests.Breaks() in D:\work\game\Tests\PureTests.cs:line 33`
	loc = TestLocation(dotnet, `D:\work\game`)
	if loc == nil || loc.File != "Tests/PureTests.cs" || loc.Line != 33 {
		t.Fatalf("dotnet location = %+v", loc)
	}
	if TestLocation("no frames here", "") != nil {
		t.Fatal("found a location in nothing")
	}
}

func TestMessage(t *testing.T) {
	if got := Message("a\nb\nc\nd", 2); got != "a\nb\n…" {
		t.Fatalf("got %q", got)
	}
}
