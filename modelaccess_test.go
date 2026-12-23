package main

import (
	"strconv"
	"strings"
	"testing"
)

func (c *tclient) models() (names []string, reason string) {
	c.t.Helper()
	m := c.must("GET", "/panel/api/models/all", nil)
	for _, x := range m["models"].([]any) {
		names = append(names, x.(map[string]any)["name"].(string))
	}
	reason, _ = m["empty_reason"].(string)
	return
}

// access returns the visible count and "model=reason" for the hidden ones, as the admin sees them.
func (c *tclient) access(uid int64) (int, string) {
	c.t.Helper()
	for _, x := range c.must("GET", "/panel/api/admin/model-access", nil)["users"].([]any) {
		u := x.(map[string]any)
		if int64(u["user_id"].(float64)) != uid {
			continue
		}
		var h []string
		for _, y := range u["hidden"].([]any) {
			z := y.(map[string]any)
			h = append(h, z["name"].(string)+"="+z["reason"].(string))
		}
		return int(u["visible"].(float64)), strings.Join(h, " ")
	}
	c.t.Fatal("user missing")
	return 0, ""
}

func TestModelAccessReasons(t *testing.T) {
	app := newTestApp(t)
	app.db.Exec(`DELETE FROM devices`)
	admin, _ := signIn(t, app, "root", "admin")
	bob, uid := signIn(t, app, "bob", "user")
	check := func(what string, n int, reason, hidden string) {
		t.Helper()
		names, why := bob.models()
		if len(names) != n || why != reason {
			t.Fatalf("%s: user sees %v, reason %q", what, names, why)
		}
		if v, h := admin.access(uid); v != n || h != hidden {
			t.Fatalf("%s: admin sees %d, %q", what, v, h)
		}
	}
	check("no device", 0, "offline", "")
	addFakeDevice(t, app, "a", "qwen3:8b", "hf.co/unsloth/gemma:q4")
	check("all models", 2, "", "")

	// "all models" plus a product still leaves nothing when no model is registered for commercial use
	app.setSettingJSON("portal", PortalConfig{CommercialOnly: true})
	commercialCache.reset()
	pid := admin.must("POST", "/panel/api/products", map[string]any{"name": "p", "enabled": true, "valid_days": 30, "currency": "USD"})["id"]
	admin.must("POST", "/panel/api/plans", map[string]any{"user_id": uid, "product_id": pid})
	check("unlicensed", 0, "closed", "hf.co/unsloth/gemma:q4=license qwen3:8b=license")
	for _, x := range admin.must("GET", "/panel/api/admin/licenses", nil)["unlicensed"].([]any) {
		admin.must("POST", "/panel/api/admin/licenses", map[string]any{"pattern": x.(map[string]any)["name"], "commercial_ok": true})
	}
	check("licensed", 2, "", "")

	app.db.Exec(`UPDATE users SET allowed_models='["qwen3:8b"]' WHERE id=?`, uid)
	check("allow-list", 1, "", "hf.co/unsloth/gemma:q4=allow")
	app.db.Exec(`UPDATE users SET allowed_models='[]' WHERE id=?`, uid)

	rt := &ModelRoute{ID: "1", Name: "chat", Enabled: true, RealNames: realHide, Members: []RouteMember{{Model: "qwen3:8b", Enabled: true, Weight: 1}}}
	app.setSettingJSON("model_routes", modelRoutes{rt})
	check("route", 2, "", "")
	rt.Members[0].Enabled = false
	app.setSettingJSON("model_routes", modelRoutes{rt})
	check("route without a usable member", 1, "", "qwen3:8b=route")
	app.setSettingJSON("model_routes", modelRoutes{})

	// the user picks a device group that has no device, then the admin deletes it
	gid, _ := app.db.Insert(`INSERT INTO device_groups(name,created_at) VALUES('g',1)`)
	bob.must("PUT", "/panel/api/prefs", map[string]any{"group_order": []int64{gid}})
	if n, why := bob.models(); len(n) != 0 || why != "groups" {
		t.Fatal(n, why)
	}
	admin.must("DELETE", "/panel/api/groups/"+strconv.FormatInt(gid, 10), nil)
	check("deleted group", 2, "", "")
	if v := app.keyViewer(&APIKey{UserID: uid, UserGroupOrder: []int64{gid}}); len(v.groups) != 0 {
		t.Fatal("API keys must skip deleted groups too", v.groups)
	}
	if st, _, _ := bob.do("GET", "/panel/api/admin/model-access", nil); st != 403 {
		t.Fatal(st)
	}
}
