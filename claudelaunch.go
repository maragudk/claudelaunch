// Package claudelaunch launches persistent Claude Code sessions inside tmux.
package claudelaunch

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	g "maragu.dev/gomponents"
	ghttp "maragu.dev/gomponents/http"

	chtml "maragu.dev/claudelaunch/html"
)

const maxRecentNames = 20

// Server serves HTTP requests that launch Claude Code sessions in tmux.
type Server struct {
	Log *slog.Logger

	// PluginsDir where Claude Code plugins are installed.
	// Defaults to ~/.claude/plugins if empty.
	PluginsDir string

	mu          sync.Mutex
	recentNames []string
}

var (
	validName  = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
	validAgent = regexp.MustCompile(`^[a-zA-Z0-9:_.-]+$`)
)

// Handler returns the HTTP handler for the server.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.index)
	mux.HandleFunc("POST /", s.launch)
	return mux
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	names := make([]string, len(s.recentNames))
	copy(names, s.recentNames)
	s.mu.Unlock()

	agents, err := listAgents(s.pluginsDir())
	if err != nil {
		s.Log.Warn("Could not list agents", "error", err)
	}

	s.render(w, r, chtml.IndexPage(names, agents))
}

// AddRecentName records a name in the recent names list.
func (s *Server) AddRecentName(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Remove duplicate if present.
	for i, n := range s.recentNames {
		if n == name {
			s.recentNames = append(s.recentNames[:i], s.recentNames[i+1:]...)
			break
		}
	}

	// Prepend.
	s.recentNames = append([]string{name}, s.recentNames...)

	// Trim to max.
	if len(s.recentNames) > maxRecentNames {
		s.recentNames = s.recentNames[:maxRecentNames]
	}
}

func (s *Server) launch(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")

	if name == "" {
		s.render(w, r, chtml.ErrorPage("name is required"))
		return
	}

	if !validName.MatchString(name) || !filepath.IsLocal(name) || name == "." {
		s.render(w, r, chtml.ErrorPage("name must be alphanumeric (dashes, underscores, and dots allowed)"))
		return
	}

	agent := r.FormValue("agent")
	if agent != "" && !validAgent.MatchString(agent) {
		s.render(w, r, chtml.ErrorPage("agent name is invalid"))
		return
	}

	result, err := s.launchSession(name, agent)
	if err != nil {
		s.Log.Error("Failed to launch session", "name", name, "error", err)
		s.render(w, r, chtml.ErrorPage("failed to launch session"))
		return
	}

	s.AddRecentName(name)
	s.Log.Info("Launched session", "session", result.Session, "url", result.URL)
	s.render(w, r, chtml.SuccessPage(chtml.LaunchResult{
		Session: result.Session,
		URL:     result.URL,
	}))
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, n g.Node) {
	ghttp.Adapt(func(w http.ResponseWriter, r *http.Request) (g.Node, error) {
		return n, nil
	})(w, r)
}

// LaunchResult holds the result of launching a session.
type LaunchResult struct {
	Session string
	URL     string
}

func (s *Server) launchSession(name, agent string) (LaunchResult, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return LaunchResult{}, fmt.Errorf("getting home dir: %w", err)
	}

	dir := filepath.Join(home, "Developer", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return LaunchResult{}, fmt.Errorf("creating directory: %w", err)
	}

	session := fmt.Sprintf("%v-%v", name, time.Now().Unix())

	agentFlag := ""
	if agent != "" {
		agentFlag = fmt.Sprintf(" --agent %v", agent)
	}

	cmd := exec.Command("tmux", "new-session", "-d", "-s", session,
		fmt.Sprintf("cd %v && claude --dangerously-skip-permissions --remote-control%v", dir, agentFlag))
	if output, err := cmd.CombinedOutput(); err != nil {
		return LaunchResult{}, fmt.Errorf("tmux: %w: %s", err, output)
	}

	url, err := pollForSessionURL(session, 30*time.Second)
	if err != nil {
		s.Log.Warn("Could not capture session URL", "session", session, "error", err)
	}

	return LaunchResult{Session: session, URL: url}, nil
}

func (s *Server) pluginsDir() string {
	if s.PluginsDir != "" {
		return s.PluginsDir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "plugins")
}

// listAgents from the fabrik plugin's agent definition files,
// found through the installed plugins index in the given plugins directory.
func listAgents(pluginsDir string) ([]chtml.Agent, error) {
	data, err := os.ReadFile(filepath.Join(pluginsDir, "installed_plugins.json"))
	if err != nil {
		return nil, fmt.Errorf("reading installed plugins: %w", err)
	}

	var installed struct {
		Plugins map[string][]struct {
			InstallPath string `json:"installPath"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(data, &installed); err != nil {
		return nil, fmt.Errorf("parsing installed plugins: %w", err)
	}

	var agents []chtml.Agent
	for key, installs := range installed.Plugins {
		plugin, _, _ := strings.Cut(key, "@")
		if plugin != "fabrik" || len(installs) == 0 {
			continue
		}

		paths, err := filepath.Glob(filepath.Join(installs[0].InstallPath, "agents", "*.md"))
		if err != nil {
			return nil, fmt.Errorf("listing agent files: %w", err)
		}

		for _, path := range paths {
			agent, err := parseAgentFile(path)
			if err != nil {
				return nil, err
			}
			agent.Name = plugin + ":" + agent.Name
			agents = append(agents, agent)
		}
	}

	slices.SortFunc(agents, func(a, b chtml.Agent) int {
		return strings.Compare(a.Name, b.Name)
	})

	return agents, nil
}

// parseAgentFile frontmatter for the agent name and optional model.
func parseAgentFile(path string) (chtml.Agent, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return chtml.Agent{}, fmt.Errorf("reading agent file: %w", err)
	}

	lines := strings.Split(string(data), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return chtml.Agent{}, fmt.Errorf("no frontmatter in %v", path)
	}

	var agent chtml.Agent
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "---" {
			break
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "name":
			agent.Name = strings.TrimSpace(value)
		case "model":
			agent.Model = strings.TrimSpace(value)
		}
	}

	if agent.Name == "" {
		return chtml.Agent{}, fmt.Errorf("no agent name in %v", path)
	}

	return agent, nil
}

var sessionURLPattern = regexp.MustCompile(`https://claude\.ai/code/session_[a-zA-Z0-9]+`)

func pollForSessionURL(session string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	interval := 500 * time.Millisecond

	for time.Now().Before(deadline) {
		cmd := exec.Command("tmux", "capture-pane", "-t", session, "-p")
		output, err := cmd.CombinedOutput()
		if err != nil {
			time.Sleep(interval)
			continue
		}

		if url := sessionURLPattern.FindString(strings.TrimSpace(string(output))); url != "" {
			return url, nil
		}

		time.Sleep(interval)
	}

	return "", fmt.Errorf("timed out waiting for session URL")
}
