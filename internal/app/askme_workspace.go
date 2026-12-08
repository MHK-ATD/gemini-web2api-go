package app

import (
	"fmt"
	"net/http"
	"os"
	"strings"
)

func askMeTemporaryRequested(r *http.Request) bool {
	values := r.Header.Values("X-AskMe-Temporary")
	return len(values) == 1 && values[0] == "1"
}

func applyRequestSlots(inner []interface{}, mc ModelConfig, signedIn bool, paid func() bool) {
	// The consumer no-hang override returns BardErrorInfo 1061 on Workspace Pro.
	if !mc.askMeChat && mc.AskMeNotebook == nil {
		applyNoHangSlots(inner, mc.Mode, signedIn, signedIn && paid(), mc.thinkWire())
	}
	if mc.askMeTemporary {
		inner[45] = 1
	}
}

func loadSecretFile(flagPath, envName string) (string, error) {
	path := flagPath
	if path == "" {
		path = os.Getenv(envName)
	}
	if path == "" {
		return "", nil
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("cannot read %s secret file", envName)
	}
	secret := strings.TrimSpace(string(contents))
	if len(secret) < 16 {
		return "", fmt.Errorf("%s secret file must contain at least 16 bytes", envName)
	}
	return secret, nil
}
