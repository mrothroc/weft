package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	if os.Getenv("WEFT_FAKE_ENGINE_WARMUP") == "1" {
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	path, err := os.Executable()
	if err != nil {
		return err
	}
	keys, err := os.ReadFile(path + ".keys")
	if err != nil {
		return err
	}
	valueKeys := strings.Fields(string(keys))
	env := make(map[string]string)
	for _, entry := range os.Environ() {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			return fmt.Errorf("malformed environment entry")
		}
		if slices.Contains(valueKeys, name) {
			env[name] = value
		} else {
			env[name] = "[value omitted]"
		}
	}
	data, err := json.Marshal(env)
	if err != nil {
		return err
	}
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		if err := os.WriteFile(path+".version.json", data, 0600); err != nil {
			return err
		}
		fmt.Println("codex-cli 0.172.0")
		return nil
	}
	if err := os.WriteFile(path+".env.json", data, 0600); err != nil {
		return err
	}
	switch filepath.Base(path) {
	case "codex":
		fmt.Println(`{"type":"thread.started","thread_id":"native-a"}`)
		fmt.Println(`{"type":"item.completed","item":{"type":"agent_message","text":"answer"}}`)
		fmt.Println(`{"type":"turn.completed"}`)
	case "stdio":
		payload, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		if err := os.WriteFile(path+".stdin", payload, 0600); err != nil {
			return err
		}
		var request struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(payload, &request); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"action": "complete", "task_id": request.TaskID})
	default:
		fmt.Println(string(data))
	}
	return nil
}
