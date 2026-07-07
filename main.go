package main

import (
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

//go:embed assets/*
var assets embed.FS

const version = "1.3"

var (
	routerIP    string
	configPath  string
	actions     []Action
	actionsMu   sync.RWMutex
	lastModTime time.Time
	httpClient  = &http.Client{Timeout: 15 * time.Second}
)

type Step struct {
	Cmd     string `json:"cmd"`
	Method  string `json:"method"`
	Body    string `json:"body"`
	Auth    string `json:"auth"`
	Host    string `json:"host"`
	WarnOn  string `json:"warn_on"`
	WarnMsg string `json:"warn_msg"`
}

type Action struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Group string `json:"group"`
	Timer int    `json:"timer,omitempty"`
	Steps []Step `json:"-"`
}

type actionFileEntry struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Group   string `json:"group"`
	Cmd     string `json:"cmd"`
	Method  string `json:"method"`
	Body    string `json:"body"`
	Auth    string `json:"auth"`
	Host    string `json:"host"`
	Steps   []Step `json:"steps"`
	Timer   int    `json:"timer"`
	WarnOn  string `json:"warn_on"`
	WarnMsg string `json:"warn_msg"`
}

type response struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

func loadConfig() error {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("failed to read %s: %v", configPath, err)
	}

	var parsed []actionFileEntry
	if err := json.Unmarshal(data, &parsed); err != nil {
		return fmt.Errorf("failed to parse %s: %v", configPath, err)
	}

	newActions := make([]Action, 0, len(parsed))
	for _, a := range parsed {
		group := a.Group
		if group == "" {
			group = "Actions"
		}

		var steps []Step
		if len(a.Steps) > 0 {
			for _, s := range a.Steps {
				method := s.Method
				if method == "" {
					method = "GET"
				}
				host := s.Host
				if host == "" {
					host = a.Host
				}
				steps = append(steps, Step{
					Cmd:     s.Cmd,
					Method:  strings.ToUpper(method),
					Body:    s.Body,
					Auth:    s.Auth,
					Host:    host,
					WarnOn:  s.WarnOn,
					WarnMsg: s.WarnMsg,
				})
			}
		} else if a.Cmd != "" {
			method := a.Method
			if method == "" {
				method = "GET"
			}
			steps = []Step{{
				Cmd:     a.Cmd,
				Method:  strings.ToUpper(method),
				Body:    a.Body,
				Auth:    a.Auth,
				Host:    a.Host,
				WarnOn:  a.WarnOn,
				WarnMsg: a.WarnMsg,
			}}
		}

		newActions = append(newActions, Action{
			ID:    a.ID,
			Name:  a.Name,
			Group: group,
			Timer: a.Timer,
			Steps: steps,
		})
	}

	actionsMu.Lock()
	actions = newActions
	actionsMu.Unlock()

	return nil
}

func watchConfig() {
	for {
		time.Sleep(5 * time.Second)
		info, err := os.Stat(configPath)
		if err != nil {
			continue
		}
		if info.ModTime().After(lastModTime) {
			lastModTime = info.ModTime()
			if err := loadConfig(); err != nil {
				fmt.Printf("%s ERROR: %v\n", ts(), err)
			} else {
				actionsMu.RLock()
				count := len(actions)
				actionsMu.RUnlock()
				fmt.Printf("%s Reloaded %d action(s)\n", ts(), count)
			}
		}
	}
}

func ts() string {
	return time.Now().UTC().Format("2006-01-02 15:04:05")
}

func sshCmd(command, host string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if host == "" {
		host = routerIP
	}

	args := []string{
		"-o", "StrictHostKeyChecking=no",
		"-o", "ConnectTimeout=5",
		fmt.Sprintf("root@%s", host),
		command,
	}

	cmd := exec.CommandContext(ctx, "ssh", args...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("command timed out after 15s")
	}
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func httpCall(step Step) (string, error) {
	var bodyReader io.Reader
	if step.Body != "" {
		bodyReader = strings.NewReader(step.Body)
	}

	req, err := http.NewRequest(step.Method, step.Cmd, bodyReader)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Dispatch/"+version)
	if step.Body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if step.Auth != "" {
		encoded := base64.StdEncoding.EncodeToString([]byte(step.Auth))
		req.Header.Set("Authorization", "Basic "+encoded)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	bodyText := strings.TrimSpace(string(body))

	fmt.Printf("%s HTTP %s %s -> %d\n", ts(), step.Method, step.Cmd, resp.StatusCode)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if bodyText != "" {
			return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, bodyText)
		}
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	return bodyText, nil
}

func runStep(step Step) (string, error) {
	if strings.HasPrefix(step.Cmd, "http://") || strings.HasPrefix(step.Cmd, "https://") {
		return httpCall(step)
	}
	return sshCmd(step.Cmd, step.Host)
}

func indexHandler(w http.ResponseWriter, r *http.Request) {
	data, err := assets.ReadFile("assets/index.html")
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(data)
}

func actionsHandler(w http.ResponseWriter, r *http.Request) {
	actionsMu.RLock()
	defer actionsMu.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(actions)
}

func runHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")

	id := strings.TrimPrefix(r.URL.Path, "/api/run/")

	actionsMu.RLock()
	var found *Action
	for i := range actions {
		if actions[i].ID == id {
			found = &actions[i]
			break
		}
	}
	actionsMu.RUnlock()

	if found == nil {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(response{Status: "error", Message: "Action not found"})
		return
	}

	fmt.Printf("%s Running action id=%s name=%q (%d step(s))\n", ts(), found.ID, found.Name, len(found.Steps))

	var lastOutput string
	for i, step := range found.Steps {
		output, err := runStep(step)
		if err != nil {
			if step.WarnOn != "" && strings.Contains(err.Error(), step.WarnOn) {
				msg := step.WarnMsg
				if msg == "" {
					msg = err.Error()
				}
				json.NewEncoder(w).Encode(response{Status: "warning", Message: msg})
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(response{
				Status:  "error",
				Message: fmt.Sprintf("Step %d failed: %s", i+1, err.Error()),
			})
			return
		}
		if output != "" {
			fmt.Printf("%s Step %d output: %s\n", ts(), i+1, output)
			lastOutput = output
		}
	}

	msg := found.Name + " executed successfully"
	if lastOutput != "" {
		msg = lastOutput
	}
	json.NewEncoder(w).Encode(response{Status: "ok", Message: msg})
}

func main() {
	routerIP = os.Getenv("ROUTER_IP")
	if routerIP == "" {
		routerIP = "10.1.1.1"
	}

	configPath = "/config/actions.json"

	info, err := os.Stat(configPath)
	if err != nil {
		fmt.Printf("%s WARNING: %v\n", ts(), err)
	} else {
		lastModTime = info.ModTime()
		if err := loadConfig(); err != nil {
			fmt.Printf("%s ERROR: %v\n", ts(), err)
		} else {
			actionsMu.RLock()
			fmt.Printf("%s Loaded %d action(s)\n", ts(), len(actions))
			actionsMu.RUnlock()
		}
	}

	go watchConfig()

	http.HandleFunc("/", indexHandler)
	http.HandleFunc("/api/actions", actionsHandler)
	http.HandleFunc("/api/run/", runHandler)
	http.HandleFunc("/dispatch.png", func(w http.ResponseWriter, r *http.Request) {
		data, err := assets.ReadFile("assets/dispatch.png")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Write(data)
	})

	http.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"version": version})
	})

	http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	fmt.Printf("%s Dispatch v%s running on :5099\n", ts(), version)
	http.ListenAndServe(":5099", nil)
}
