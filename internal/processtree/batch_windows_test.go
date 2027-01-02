package processtree

import "testing"

func TestBatchCommandLine(t *testing.T) {
	got, err := batchCommandLine(`C:\John Smith\client.cmd`, []string{"mcp", "--env", `HOME=C:\x`, `{"a": "b c"}`})
	want := `cmd.exe /e:on /v:off /s /c ""C:\John Smith\client.cmd" mcp --env "HOME=C:\x" "{\""a\"": \""b" "c\""}""`
	if err != nil || got != want {
		t.Errorf("line = %v\n got %s\nwant %s", err, got, want)
	}
}
