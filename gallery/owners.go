package gallery

// Whose an entry is, for the app's "Mine". In this order:
//  1. a folder group that is not the catch-all (-groups "BOB=bob-*,phone-bob-old"):
//     the folder decides;
//  2. in the catch-all group ("ALICE=*"): the camera that took it, if the auth file
//     gives that model to an account (modelOwners, e.g. Phone B to bob);
//  3. otherwise the catch-all group.
// This only sorts what is shown. Everyone with an account sees all of it.

import (
	"sort"
	"strings"
)

// catchAll is the group of the rule that matches any folder, or "".
func catchAll() string {
	for _, r := range groupRules {
		for _, p := range r.patterns {
			if p == "*" {
				return r.name
			}
		}
	}
	return ""
}

// Mine selects one account's entries.
type Mine struct {
	Group  string   // the account's folder group, "" if it has none
	Models []string // camera models the auth file gives this account
	Others []string // camera models it gives to other accounts
}

func mineOf(account string, modelOwners map[string]string) Mine {
	m := Mine{Group: ownGroup(account)}
	for model, owner := range modelOwners {
		if owner == account {
			m.Models = append(m.Models, model)
		} else if owner != "" {
			m.Others = append(m.Others, model)
		}
	}
	sort.Strings(m.Models)
	sort.Strings(m.Others)
	return m
}

func (m Mine) any(hasModels bool) bool {
	return m.Group != "" || (hasModels && len(m.Models) > 0 && catchAll() != "")
}

func modelList(models []string) (string, []interface{}) {
	args := make([]interface{}, len(models))
	for i, s := range models {
		args[i] = s
	}
	return "sha256 IN (SELECT sha256 FROM media_info WHERE model IN (?" + strings.Repeat(",?", len(models)-1) + "))", args
}

func (d *DB) mineCondition(m Mine) (string, []interface{}) {
	rest := catchAll()
	if m.Group != "" && strings.EqualFold(m.Group, rest) {
		// the catch-all account: its group, without what another account's camera took
		if !d.hasDevices || len(m.Others) == 0 {
			return "folder_group(vpath) = ?", []interface{}{m.Group}
		}
		c, a := modelList(m.Others)
		return "(folder_group(vpath) = ? AND (sha256 IS NULL OR NOT " + c + "))", append([]interface{}{m.Group}, a...)
	}
	var parts []string
	var args []interface{}
	if m.Group != "" {
		parts, args = append(parts, "folder_group(vpath) = ?"), append(args, m.Group)
	}
	if d.hasDevices && len(m.Models) > 0 && rest != "" {
		c, a := modelList(m.Models)
		parts, args = append(parts, "(folder_group(vpath) = ? AND "+c+")"), append(append(args, rest), a...)
	}
	if len(parts) == 0 {
		return "1=0", nil
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

// ownerName is who an entry is listed under: place is its folder group.
func ownerName(place, model string, modelOwners map[string]string) string {
	if place != "" && place == catchAll() {
		if o := modelOwners[model]; o != "" {
			return strings.ToUpper(o)
		}
	}
	return place
}
