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
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed assets/*
var assets embed.FS

const version = "1.5.1"

var (
	routerIP       string
	configPath     string
	envPath        string
	actions        []Action
	actionsMu      sync.RWMutex
	lastModTime    time.Time
	lastEnvModTime time.Time
	envVars        = map[string]string{}
	httpClient     = &http.Client{Timeout: 15 * time.Second}

	autoOff = struct {
		sync.Mutex
		at     map[string]time.Time
		timers map[string]*time.Timer
	}{at: map[string]time.Time{}, timers: map[string]*time.Timer{}}
)

var placeholderPattern = regexp.MustCompile(`\{\{([A-Za-z_][A-Za-z0-9_]*)\}\}`)

// optionIDPattern limits picked option ids to characters that are safe to
// splice into a URL or a shell command unquoted.
var optionIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:@-]{1,128}$`)

const optionPlaceholder = "{option}"

func loadEnvFile() {
	data, err := os.ReadFile(envPath)
	if err != nil {
		envVars = map[string]string{}
		return
	}

	vars := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		vars[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(val), `"'`)
	}
	envVars = vars
}

func expandPlaceholders(data []byte) []byte {
	return placeholderPattern.ReplaceAllFunc(data, func(match []byte) []byte {
		key := placeholderPattern.FindSubmatch(match)[1]
		val, ok := envVars[string(key)]
		if !ok {
			return match
		}
		// {{VAR}} always sits inside an existing JSON string literal, so
		// JSON-escape the value and strip the Marshal-added outer quotes.
		escaped, _ := json.Marshal(val)
		return escaped[1 : len(escaped)-1]
	})
}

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
	ID          string `json:"id"`
	Name        string `json:"name"`
	NameOn      string `json:"name_on,omitempty"`
	NameOff     string `json:"name_off,omitempty"`
	MsgOn       string `json:"-"`
	MsgOff      string `json:"-"`
	ColorOn     string `json:"color_on,omitempty"`
	ColorOff    string `json:"color_off,omitempty"`
	Group       string `json:"group"`
	Timer       int    `json:"timer,omitempty"`
	AutoOff     int    `json:"-"`
	Toggle      bool   `json:"toggle,omitempty"`
	StatusMatch string `json:"-"`
	Pick        bool   `json:"pick,omitempty"`
	PickTitle   string `json:"pick_title,omitempty"`
	PickEmpty   string `json:"pick_empty,omitempty"`
	Steps       []Step `json:"-"`
	StatusStep  Step   `json:"-"`
	OptionsStep Step   `json:"-"`
	OnSteps     []Step `json:"-"`
	OffSteps    []Step `json:"-"`
}

type actionFileEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	NameOn      string `json:"name_on"`
	NameOff     string `json:"name_off"`
	MsgOn       string `json:"msg_on"`
	MsgOff      string `json:"msg_off"`
	ColorOn     string `json:"color_on"`
	ColorOff    string `json:"color_off"`
	Group       string `json:"group"`
	Cmd         string `json:"cmd"`
	Method      string `json:"method"`
	Body        string `json:"body"`
	Auth        string `json:"auth"`
	Host        string `json:"host"`
	Steps       []Step `json:"steps"`
	Timer       int    `json:"timer"`
	AutoOff     int    `json:"auto_off"`
	WarnOn      string `json:"warn_on"`
	WarnMsg     string `json:"warn_msg"`
	StatusCmd   string `json:"status_cmd"`
	StatusAuth  string `json:"status_auth"`
	StatusMatch string `json:"status_match"`
	CmdOn       string `json:"cmd_on"`
	StepsOn     []Step `json:"steps_on"`
	CmdOff      string `json:"cmd_off"`
	StepsOff    []Step `json:"steps_off"`
	OptionsCmd  string `json:"options_cmd"`
	OptionsAuth string `json:"options_auth"`
	PickTitle   string `json:"pick_title"`
	PickEmpty   string `json:"pick_empty"`
}

// pickOption is one choice returned by a pick action's options_cmd.
type pickOption struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
}

type response struct {
	Status    string `json:"status"`
	Message   string `json:"message"`
	State     string `json:"state,omitempty"`
	AutoOffAt int64  `json:"auto_off_at,omitempty"`
}

// scheduleAutoOff (re)arms the in-process timer that runs offSteps after delay.
func scheduleAutoOff(id, name string, delay time.Duration, offSteps []Step) time.Time {
	fireAt := time.Now().Add(delay)
	autoOff.Lock()
	defer autoOff.Unlock()
	if t := autoOff.timers[id]; t != nil {
		t.Stop()
	}
	autoOff.at[id] = fireAt
	autoOff.timers[id] = time.AfterFunc(delay, func() {
		fmt.Printf("%s Running auto-off for %q\n", ts(), name)
		for i, step := range offSteps {
			if out, err := runStep(step); err != nil {
				fmt.Printf("%s Auto-off %q step %d failed: %s\n", ts(), name, i+1, summarize(err.Error()))
			} else if out != "" {
				fmt.Printf("%s Auto-off %q step %d output: %s\n", ts(), name, i+1, out)
			}
		}
		autoOff.Lock()
		delete(autoOff.at, id)
		delete(autoOff.timers, id)
		autoOff.Unlock()
	})
	return fireAt
}

// cancelAutoOff clears any pending auto-off timer for id (e.g. toggled off early).
func cancelAutoOff(id string) {
	autoOff.Lock()
	defer autoOff.Unlock()
	if t := autoOff.timers[id]; t != nil {
		t.Stop()
	}
	delete(autoOff.at, id)
	delete(autoOff.timers, id)
}

// autoOffAt returns the unix time a pending auto-off will fire, or 0 if none.
func autoOffAt(id string) int64 {
	autoOff.Lock()
	defer autoOff.Unlock()
	if at, ok := autoOff.at[id]; ok {
		return at.Unix()
	}
	return 0
}

func buildSteps(cmd, method, body, auth, host, warnOn, warnMsg string, steps []Step, parentHost string) []Step {
	if len(steps) > 0 {
		result := make([]Step, 0, len(steps))
		for _, s := range steps {
			m := s.Method
			if m == "" {
				m = "GET"
			}
			h := s.Host
			if h == "" {
				h = parentHost
			}
			result = append(result, Step{
				Cmd:     s.Cmd,
				Method:  strings.ToUpper(m),
				Body:    s.Body,
				Auth:    s.Auth,
				Host:    h,
				WarnOn:  s.WarnOn,
				WarnMsg: s.WarnMsg,
			})
		}
		return result
	}
	if cmd != "" {
		m := method
		if m == "" {
			m = "GET"
		}
		return []Step{{
			Cmd:     cmd,
			Method:  strings.ToUpper(m),
			Body:    body,
			Auth:    auth,
			Host:    host,
			WarnOn:  warnOn,
			WarnMsg: warnMsg,
		}}
	}
	return nil
}

func loadConfig() error {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("failed to read %s: %v", configPath, err)
	}

	loadEnvFile()
	data = expandPlaceholders(data)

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

		steps := buildSteps(a.Cmd, a.Method, a.Body, a.Auth, a.Host, a.WarnOn, a.WarnMsg, a.Steps, a.Host)

		toggle := a.StatusCmd != ""
		var statusStep Step
		var onSteps, offSteps []Step
		if toggle {
			statusStep = Step{Cmd: a.StatusCmd, Host: a.Host, Auth: a.StatusAuth}
			onSteps = buildSteps(a.CmdOn, "", "", "", a.Host, "", "", a.StepsOn, a.Host)
			offSteps = buildSteps(a.CmdOff, "", "", "", a.Host, "", "", a.StepsOff, a.Host)
		}

		pick := a.OptionsCmd != "" && !toggle
		var optionsStep Step
		if pick {
			optionsStep = Step{Cmd: a.OptionsCmd, Method: "GET", Host: a.Host, Auth: a.OptionsAuth}
		}

		newActions = append(newActions, Action{
			ID:          a.ID,
			Name:        a.Name,
			NameOn:      a.NameOn,
			NameOff:     a.NameOff,
			MsgOn:       a.MsgOn,
			MsgOff:      a.MsgOff,
			ColorOn:     a.ColorOn,
			ColorOff:    a.ColorOff,
			Group:       group,
			Timer:       a.Timer,
			AutoOff:     a.AutoOff,
			Toggle:      toggle,
			StatusMatch: a.StatusMatch,
			Pick:        pick,
			PickTitle:   a.PickTitle,
			PickEmpty:   a.PickEmpty,
			Steps:       steps,
			StatusStep:  statusStep,
			OptionsStep: optionsStep,
			OnSteps:     onSteps,
			OffSteps:    offSteps,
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

		envChanged := false
		if envInfo, err := os.Stat(envPath); err == nil && envInfo.ModTime().After(lastEnvModTime) {
			lastEnvModTime = envInfo.ModTime()
			envChanged = true
		}

		if info.ModTime().After(lastModTime) || envChanged {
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

func toggleIsOn(a *Action, statusOut string, statusErr error) bool {
	if statusErr != nil {
		return false
	}
	if a.StatusMatch != "" {
		return strings.Contains(statusOut, a.StatusMatch)
	}
	out := strings.TrimSpace(statusOut)
	if i := strings.LastIndexAny(out, "\n\r"); i != -1 {
		out = strings.TrimSpace(out[i+1:])
	}
	return strings.EqualFold(out, "true")
}

func summarize(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexAny(s, "\n\r"); i != -1 {
		s = strings.TrimSpace(s[i+1:])
	}
	const maxLen = 160
	if len(s) > maxLen {
		s = s[:maxLen] + "…"
	}
	return s
}

func ts() string {
	return time.Now().UTC().Format("2006-01-02 15:04:05")
}

func sshCmd(command, host string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	if host == "" {
		host = routerIP
	}
	target := host
	if !strings.Contains(target, "@") {
		target = fmt.Sprintf("root@%s", target)
	}

	args := []string{
		"-o", "StrictHostKeyChecking=no",
		"-o", "ConnectTimeout=5",
		// OpenSSH 10.1+ warns on stderr about servers without post-quantum key
		// exchange. Output is read with stderr, so the warning would show up in
		// results and break options_cmd's JSON.
		"-o", "WarnWeakCrypto=no",
		target,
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

// findAction returns the action with the given id, or nil if none matches.
func findAction(id string) *Action {
	actionsMu.RLock()
	defer actionsMu.RUnlock()
	for i := range actions {
		if actions[i].ID == id {
			return &actions[i]
		}
	}
	return nil
}

func runHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")

	id := strings.TrimPrefix(r.URL.Path, "/api/run/")
	found := findAction(id)

	if found == nil {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(response{Status: "error", Message: "Action not found"})
		return
	}

	steps := found.Steps
	if found.Pick {
		option := r.URL.Query().Get("option")
		if !optionIDPattern.MatchString(option) {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(response{Status: "error", Message: "Missing or invalid option"})
			return
		}
		steps = withOption(steps, option)
	}
	newState := ""
	if found.Toggle {
		statusOut, statusErr := runStep(found.StatusStep)
		isOn := toggleIsOn(found, statusOut, statusErr)
		if isOn {
			steps = found.OffSteps
			newState = "off"
		} else {
			steps = found.OnSteps
			newState = "on"
		}
	}

	fmt.Printf("%s Running action id=%s name=%q (%d step(s))\n", ts(), found.ID, found.Name, len(steps))

	var lastOutput string
	var warnMsg string
	for i, step := range steps {
		output, err := runStep(step)
		if err != nil {
			if step.WarnOn != "" && strings.Contains(err.Error(), step.WarnOn) {
				warnMsg = step.WarnMsg
				if warnMsg == "" {
					warnMsg = summarize(err.Error())
				}
				continue
			}
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(response{
				Status:  "error",
				Message: fmt.Sprintf("Step %d failed: %s", i+1, summarize(err.Error())),
			})
			return
		}
		if output != "" {
			fmt.Printf("%s Step %d output: %s\n", ts(), i+1, output)
			lastOutput = output
		}
	}

	var offAt int64
	if found.Toggle && newState == "on" && found.AutoOff > 0 {
		delay := time.Duration(found.AutoOff) * time.Second
		offAt = scheduleAutoOff(found.ID, found.Name, delay, found.OffSteps).Unix()
		fmt.Printf("%s Scheduled auto-off for %q in %s\n", ts(), found.Name, delay)
	}
	if found.Toggle && newState == "off" {
		cancelAutoOff(found.ID)
	}

	if warnMsg != "" {
		json.NewEncoder(w).Encode(response{Status: "warning", Message: warnMsg, State: newState, AutoOffAt: offAt})
		return
	}

	var msg string
	switch {
	case found.Toggle && newState == "on":
		switch {
		case found.MsgOn != "":
			msg = found.MsgOn
		case found.NameOn != "":
			msg = found.NameOn
		default:
			msg = found.Name + " started"
		}
	case found.Toggle && newState == "off":
		switch {
		case found.MsgOff != "":
			msg = found.MsgOff
		case found.NameOff != "":
			msg = found.NameOff
		default:
			msg = found.Name + " stopped"
		}
	case lastOutput != "":
		msg = summarize(lastOutput)
	default:
		msg = found.Name + " executed successfully"
	}
	json.NewEncoder(w).Encode(response{Status: "ok", Message: msg, State: newState, AutoOffAt: offAt})
}

// withOption returns a copy of steps with {option} replaced by the picked id.
func withOption(steps []Step, option string) []Step {
	out := make([]Step, len(steps))
	for i, s := range steps {
		s.Cmd = strings.ReplaceAll(s.Cmd, optionPlaceholder, option)
		s.Body = strings.ReplaceAll(s.Body, optionPlaceholder, option)
		out[i] = s
	}
	return out
}

// optionsHandler runs a pick action's options_cmd and returns its choices.
// The command must output a JSON array of {"id","label","detail"}.
func optionsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	id := strings.TrimPrefix(r.URL.Path, "/api/options/")
	found := findAction(id)
	if found == nil || !found.Pick {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(response{Status: "error", Message: "Pick action not found"})
		return
	}

	out, err := runStep(found.OptionsStep)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(response{Status: "error", Message: "Loading options failed: " + summarize(err.Error())})
		return
	}
	var opts []pickOption
	if err := json.Unmarshal([]byte(out), &opts); err != nil {
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(response{Status: "error", Message: "Options are not a JSON array of {id, label}: " + summarize(err.Error())})
		return
	}
	valid := make([]pickOption, 0, len(opts))
	for _, o := range opts {
		if optionIDPattern.MatchString(o.ID) {
			if o.Label == "" {
				o.Label = o.ID
			}
			valid = append(valid, o)
		}
	}
	json.NewEncoder(w).Encode(map[string]any{"status": "ok", "options": valid})
}

func statusHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	id := strings.TrimPrefix(r.URL.Path, "/api/status/")
	found := findAction(id)

	if found == nil || !found.Toggle {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(response{Status: "error", Message: "Toggle action not found"})
		return
	}

	out, err := runStep(found.StatusStep)
	state := "off"
	if toggleIsOn(found, out, err) {
		state = "on"
	}
	resp := response{Status: "ok", State: state}
	if state == "on" {
		resp.AutoOffAt = autoOffAt(id)
	} else {
		cancelAutoOff(id)
	}
	json.NewEncoder(w).Encode(resp)
}

func main() {
	routerIP = os.Getenv("ROUTER_IP")
	if routerIP == "" {
		routerIP = "10.1.1.1"
	}

	configPath = "/config/actions.json"
	envPath = filepath.Join(filepath.Dir(configPath), ".env")
	if envInfo, err := os.Stat(envPath); err == nil {
		lastEnvModTime = envInfo.ModTime()
	}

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
	http.HandleFunc("/api/status/", statusHandler)
	http.HandleFunc("/api/options/", optionsHandler)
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
