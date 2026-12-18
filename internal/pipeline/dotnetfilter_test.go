package pipeline

import "testing"

func TestDotnetFilterEscapesParameterizedNames(t *testing.T) {
	got := dotnetFilter([]string{"Ns.Calc.Adds(1,2)", "Ns.Calc.Plain", `Ns.Text.Says("a|b",!x)`})
	want := `FullyQualifiedName=Ns.Calc.Adds\(1,2\)|FullyQualifiedName=Ns.Calc.Plain|FullyQualifiedName=Ns.Text.Says\("a\|b",\!x\)`
	if got != want {
		t.Fatalf("filter =\n%s\nwant\n%s", got, want)
	}
}
