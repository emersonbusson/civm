package specs

import "fmt"

type ToolVersion struct {
	Name     string
	Versions []string
	Source   string
}

func (t ToolVersion) Preferred() string {
	if len(t.Versions) == 0 {
		return ""
	}
	return t.Versions[0]
}

type RunnerImageSpec struct {
	OSDistro     string
	OSVersion    string
	Kernel       string
	UpstreamURL  string
	ImageVersion string
	Tools        []ToolVersion
}

func Ubuntu2404() RunnerImageSpec {
	return RunnerImageSpec{
		OSDistro:     "Ubuntu",
		OSVersion:    "24.04.5 LTS",
		Kernel:       "7.0.0-1020-azure",
		ImageVersion: "20261129.29.1",
		UpstreamURL:  "https://github.com/actions/runner-images/blob/main/images/ubuntu/Ubuntu2404-Readme.md",
		Tools: []ToolVersion{
			{
				Name:     "go",
				Versions: []string{"1.27.4", "1.26.11", "1.25.14"},
				Source:   "go.dev/dl",
			},
			{
				Name:     "node",
				Versions: []string{"24.22.3", "26.13.1", "22.23.5"},
				Source:   "lts/krypton via nvm; apt nodejs",
			},
			{
				Name:     "python",
				Versions: []string{"3.12.16", "3.11.18", "3.13.18", "3.14.10", "3.15.2"},
				Source:   "apt + pyenv (multi-version)",
			},
			{
				Name:     "docker",
				Versions: []string{"28.0.4"},
				Source:   "download.docker.com/linux/ubuntu",
			},
			{
				Name:     "docker-compose",
				Versions: []string{"2.38.2"},
				Source:   "docker-compose-plugin (apt)",
			},
			{
				Name:     "gh",
				Versions: []string{"2.106.0"},
				Source:   "cli.github.com/packages",
			},
			{
				Name:     "git",
				Versions: []string{"2.56.1"},
				Source:   "ppa:git-core/ppa",
			},
			{
				Name:     "jq",
				Versions: []string{"1.7"},
				Source:   "apt (jammy/noble)",
			},
			{
				Name:     "yq",
				Versions: []string{"4.54.3"},
				Source:   "github.com/mikefarah/yq/releases",
			},
		},
	}
}

func (s RunnerImageSpec) FindTool(name string) (ToolVersion, bool) {
	for _, t := range s.Tools {
		if t.Name == name {
			return t, true
		}
	}
	return ToolVersion{}, false
}

func (s RunnerImageSpec) Render() string {
	out := fmt.Sprintf("Target image: %s %s (kernel %s, build %s)\n",
		s.OSDistro, s.OSVersion, s.Kernel, s.ImageVersion)
	out += fmt.Sprintf("Source: %s\n\n", s.UpstreamURL)
	out += fmt.Sprintf("%-16s %-12s %s\n", "Tool", "Preferred", "Available")
	out += "----------------------------------------------------------\n"
	for _, t := range s.Tools {
		out += fmt.Sprintf("%-16s %-12s %v\n", t.Name, t.Preferred(), t.Versions)
	}
	return out
}
