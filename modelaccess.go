// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Why a user sees fewer models than are installed. Several settings can hide a model (the user's
// allow-list, the commercial-use list, model routes, the user's own device groups), so the admin
// pages show for every user how many models are really available and what hides the rest.

import (
	"net/http"
	"sort"
)

const (
	hideGroups  = "groups"  // not on any device in the groups the user picked
	hideAllow   = "allow"   // not in the user's allow-list
	hideLicense = "license" // not registered as OK for commercial use
	hideRoute   = "route"   // a model route hides the real name and offers this user nothing instead
)

type hiddenModel struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// hiddenModels explains every installed model the viewer gets neither by its own name nor through a
// route. all is allModels(nil); visible is what visibleModels returned for v.
func (a *App) hiddenModels(v modelViewer, all, visible []*ModelEntry) []hiddenModel {
	routes := a.modelRoutes()
	shown, inGroups := map[string]bool{}, map[string]bool{}
	for _, e := range visible {
		if !e.Route {
			shown[normModel(e.Name)] = true
		} else if rt := routes.find(e.Name); rt != nil {
			for _, m := range rt.Members {
				if m.Enabled && a.mayUse(v, m.Model, rt.Name) {
					shown[normModel(m.Model)] = true
				}
			}
		}
	}
	if len(v.groups) > 0 {
		for _, e := range a.allModels(v.groups) {
			inGroups[normModel(e.Name)] = true
		}
	}
	out := []hiddenModel{}
	for _, e := range all {
		n := normModel(e.Name)
		if shown[n] {
			continue
		}
		// the allow-lists may name a route instead of the real model
		listed := a.listsAllow(v, e.Name, "")
		for _, rt := range routes {
			for _, m := range rt.Members {
				if rt.Enabled && m.Enabled && normModel(m.Model) == n {
					listed = listed || a.listsAllow(v, e.Name, rt.Name)
				}
			}
		}
		h := hiddenModel{Name: e.Name, Reason: hideRoute}
		switch {
		case !listed:
			h.Reason = hideAllow
		case !a.commercialAllowed(v.uid, e.Name):
			h.Reason = hideLicense
		case len(v.groups) > 0 && !inGroups[n]:
			h.Reason = hideGroups
		}
		out = append(out, h)
	}
	return out
}

// emptyReason tells a user without any model whether they can do something about it themselves:
// "offline" (no device has models right now), "groups" (their own device-group choice) or
// "closed" (the admin has not opened any model to them).
func (a *App) emptyReason(v modelViewer) string {
	all := a.allModels(nil)
	if len(all) == 0 {
		return "offline"
	}
	for _, h := range a.hiddenModels(v, all, nil) {
		if h.Reason == hideGroups {
			return "groups"
		}
	}
	return "closed"
}

type userModelAccess struct {
	UserID  int64         `json:"user_id"`
	Visible int           `json:"visible"`
	Hidden  []hiddenModel `json:"hidden"`
}

// hModelAccess: what every non-admin user can really use (admin pages).
func (a *App) hModelAccess(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.Query(`SELECT id,allowed_models,group_order FROM users WHERE role<>'admin' ORDER BY id`)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	type row struct {
		id             int64
		models, groups string
	}
	var users []row
	for rows.Next() {
		var x row
		if rows.Scan(&x.id, &x.models, &x.groups) == nil {
			users = append(users, x)
		}
	}
	rows.Close()
	all := a.allModels(nil)
	type result struct {
		visible int
		hidden  []hiddenModel
	}
	// the answer only depends on these two settings, and most users share them
	same := map[string]result{}
	out := []userModelAccess{}
	for _, x := range users {
		k := x.models + "|" + x.groups
		res, ok := same[k]
		if !ok {
			v := a.userViewer(&User{ID: x.id, Role: "user", AllowedModels: parseModelList(x.models)})
			vis := a.visibleModels(v)
			res = result{len(vis), a.hiddenModels(v, all, vis)}
			same[k] = res
		}
		out = append(out, userModelAccess{x.id, res.visible, res.hidden})
	}
	writeJSON(w, 200, map[string]any{"installed": len(all), "users": out})
}

// unlicensedModels lists the installed models the commercial-use list does not open to users.
func (a *App) unlicensedModels(list []ModelLicense) []map[string]any {
	out := []map[string]any{}
	for _, e := range a.allModels(nil) {
		if l := licenseFor(list, e.Name); l == nil || !l.CommercialOK {
			out = append(out, map[string]any{"name": e.Name, "listed": l != nil})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["name"].(string) < out[j]["name"].(string) })
	return out
}
