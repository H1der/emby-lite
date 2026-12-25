package metatube

import (
	"reflect"
	"testing"
)

func TestParseSubstitutionTable(t *testing.T) {
	raw := "# comment\r\n  \n  # indented comment\n旧标题=新标题\r\nfoo = bar=baz \n删除我=\n无等号行\n=空键\n  保留空格  =  新值  \n"
	got := ParseSubstitutionTable(raw)
	want := SubstitutionTable{
		{Old: "旧标题", New: "新标题"},
		{Old: "foo", New: "bar=baz"},
		{Old: "删除我", New: ""},
		{Old: "保留空格", New: "新值"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseSubstitutionTable() = %#v, want %#v", got, want)
	}
}

func TestSubstitutionTableApply(t *testing.T) {
	table := ParseSubstitutionTable(`
# 标题替换
旧标题=新标题
S1=第一季
删掉=
foo=bar=baz
`)
	got := table.Apply("旧标题 删掉 S1 foo")
	want := "新标题  第一季 bar=baz"
	if got != want {
		t.Fatalf("Apply() = %q, want %q", got, want)
	}
	if table.Apply("") != "" {
		t.Fatalf("empty input should stay empty")
	}
	var empty SubstitutionTable
	if empty.Apply("abc") != "abc" {
		t.Fatalf("empty table should return input unchanged")
	}
}

func TestSubstitutionOrder(t *testing.T) {
	table := ParseSubstitutionTable("A=B\nB=C\n")
	if got := table.Apply("A"); got != "C" {
		t.Fatalf("rules should apply in order, got %q", got)
	}
}

func TestApplySubstitutionTables(t *testing.T) {
	titleTable := "旧=新\n"
	genreTable := "剧情=Story\n"
	got := ApplySubstitutionTables("旧 剧情", titleTable, "", genreTable)
	if got != "新 Story" {
		t.Fatalf("ApplySubstitutionTables() = %q", got)
	}
	if ApplySubstitutionTables("abc") != "abc" {
		t.Fatalf("no tables should return input unchanged")
	}
}
