package goloom

import (
	"fmt"
	"net/http"
	"testing"
)

func TestPostgresPerChatModelPreferences(t *testing.T) {
	ctx, db, cfg := accessFixture(t)
	a, err := New(ctx, cfg, db)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	h := a.Handler()
	register := func(email string) (user, *http.Cookie) {
		w := apiAccess(t, h, "POST", "/api/auth/register", loginBody(email, ""), nil, 201)
		return parseAccess[user](t, w), w.Result().Cookies()[0]
	}
	_, owner := register("prefs-owner@example.test")
	other, member := register("prefs-member@example.test")
	create := func(ck *http.Cookie, body string) chat {
		return parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", body, ck, 201))
	}
	legacy := create(owner, `{"title":"old chat"}`)
	p := parseAccess[provider](t, apiAccess(t, h, "POST", "/api/providers", `{"name":"Main","kind":"deepseek","model":"standard","api_key":"fixture"}`, owner, 201))
	r := parseAccess[provider](t, apiAccess(t, h, "POST", "/api/providers", `{"name":"Worker","kind":"pulse_relay","base_url":"https://pulse.example.test","model":"worker","api_key":"fixture"}`, owner, 201))
	prefs := fmt.Sprintf(`{"provider_id":%q,"model":"one","pulse_provider_id":%q,"pulse_model":"helper"}`, p.ID, r.ID)
	fresh := create(owner, fmt.Sprintf(`{"title":"new chat","preferences":%s}`, prefs))
	path := "/api/chats/" + legacy.ID + "/preferences"
	apiAccess(t, h, "PUT", path, prefs, nil, 401)
	apiAccess(t, h, "PUT", path, prefs, member, 404)
	// Existing NULL preferences and new selections survive a subsequent migration.
	if err = a.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]*modelPreferences {
		items := parseAccess[[]chat](t, apiAccess(t, h, "GET", "/api/chats", "", owner, 200))
		m := map[string]*modelPreferences{}
		for _, it := range items {
			m[it.ID] = it.Preferences
		}
		return m
	}
	if cs := read(); len(cs) != 2 || cs[legacy.ID] != nil || cs[fresh.ID] == nil || cs[fresh.ID].PulseModel != "helper" {
		t.Fatal(cs)
	}
	apiAccess(t, h, "PUT", path, fmt.Sprintf(`{"provider_id":%q,"model":"two"}`, p.ID), owner, 204)
	if cs := read(); cs[legacy.ID].Model != "two" || cs[fresh.ID].Model != "one" {
		t.Fatal(cs)
	}
	apiAccess(t, h, "PUT", path, fmt.Sprintf(`{"provider_id":%q,"pulse_provider_id":%q}`, r.ID, r.ID), owner, 400)
	mc := create(member, `{"title":"shared chat"}`)
	mpath := "/api/chats/" + mc.ID + "/preferences"
	apiAccess(t, h, "PUT", mpath, prefs, member, 404)
	g := parseAccess[grant](t, apiAccess(t, h, "POST", "/api/admin/grants", fmt.Sprintf(`{"provider_id":%q,"user_id":%q}`, p.ID, other.ID), owner, 201))
	apiAccess(t, h, "PUT", mpath, fmt.Sprintf(`{"provider_id":%q,"model":"override"}`, g.ID), member, 400)
	gp := fmt.Sprintf(`{"provider_id":%q}`, g.ID)
	apiAccess(t, h, "PUT", mpath, gp, member, 204)
	apiAccess(t, h, "DELETE", "/api/admin/grants/"+g.ID, "", owner, 204)
	apiAccess(t, h, "PUT", mpath, gp, member, 404)
}
