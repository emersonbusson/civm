package runner

import (
	"sort"
	"strings"
)

const orgRunnerNameSuffix = "-org"

const gateRunnerNameSuffix = "-gate"

type Collision struct {
	RepoUnit string

	RepoName string

	Repo string

	Owner string

	OrgUnit string

	OrgName string

	RepoActive bool
}

func isOrgRunner(s Status) bool {
	if !strings.HasSuffix(s.Name, orgRunnerNameSuffix) {
		return false
	}

	return s.Repo != "" && !strings.Contains(s.Repo, "/")
}

func isGateRunner(s Status) bool {
	return strings.HasSuffix(s.Name, gateRunnerNameSuffix)
}

func orgOwner(s Status) string {
	return s.Repo
}

func repoOwner(s Status) string {
	idx := strings.Index(s.Repo, "/")
	if idx <= 0 {
		return ""
	}
	return s.Repo[:idx]
}

func DetectCollisions(units []Status) []Collision {

	orgByOwner := map[string]Status{}
	for _, u := range units {
		if isGateRunner(u) {
			continue
		}
		if !isOrgRunner(u) {
			continue
		}
		owner := orgOwner(u)
		if owner == "" {
			continue
		}
		if _, seen := orgByOwner[owner]; !seen {
			orgByOwner[owner] = u
		}
	}
	if len(orgByOwner) == 0 {
		return nil
	}

	var collisions []Collision
	for _, u := range units {
		if isGateRunner(u) {
			continue
		}
		if isOrgRunner(u) {
			continue
		}
		owner := repoOwner(u)
		if owner == "" {
			continue
		}
		org, ok := orgByOwner[owner]
		if !ok {
			continue
		}
		collisions = append(collisions, Collision{
			RepoUnit:   u.UnitName,
			RepoName:   u.Name,
			Repo:       u.Repo,
			Owner:      owner,
			OrgUnit:    org.UnitName,
			OrgName:    org.Name,
			RepoActive: u.ActiveState == "active" && u.SubState == "running",
		})
	}
	sort.Slice(collisions, func(i, j int) bool {
		return collisions[i].RepoUnit < collisions[j].RepoUnit
	})
	return collisions
}
