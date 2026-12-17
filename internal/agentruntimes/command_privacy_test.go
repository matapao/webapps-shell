package agentruntimes

import "testing"

func TestSensitiveCommand(t *testing.T) {
	for _, cmd := range []string{
		"cmd --token value", "cmd --client-secret=value", "cmd --private-key value", "cmd --API_KEY value",
		"cmd --passphrase value", "cmd -H 'X-Key: value'", "cmd -H 'Authorization: Basic value'",
		"Basic eDp5", "bAsIc dTphYg==", "basic yjpr", "Basic eDo=",
		"curl -u user:value", "curl --user=user:value", "curl -sSuuser:value", "curl -b 'a=b'",
		"docker login -p value", "mysql -pvalue", "sshpass -p value ssh host", "sqlcmd -P value",
		"export MY_API_TOKEN=value", "ssh://user:value@localhost", "cmd --oauth2-bearer value",
		"cmd https://example.invalid/?access_token=value", "cmd --cookie value",
	} {
		if !SensitiveCommand(cmd) {
			t.Errorf("missing private argument in fixture %q", cmd)
		}
	}
	for _, cmd := range []string{
		"mkdir -p assets", "git checkout -b feature", "env -u PATH echo done", "go test -p 1 ./...",
		"NODE_ENV=test npm test", "node -p '1+1'", "cat credentials.go", "printf '%s' '$TOKEN'",
		"curl -s https://example.invalid/path", "git status --untracked-files=no",
		"curl -H 'Content-Type: application/json' https://example.invalid",
		"Make a basic timer.", "Basic app", "echo 'a basic timer'",
	} {
		if SensitiveCommand(cmd) {
			t.Errorf("ordinary command treated as a credential: %q", cmd)
		}
	}
}
