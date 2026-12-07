package store

import "testing"

func TestUpsertSiteRejectsForgedHostAndUsername(t *testing.T) {
	db := openTestDB(t)
	cases := []Site{
		{Host: "", Username: "u"},
		{Host: "example.com evil", Username: "u"},
		{Host: "example.com\nknown_hosts_line", Username: "u"},
		{Host: "user@example.com", Username: "u"},
		{Host: "example.com", Username: ""},
		{Host: "example.com", Username: "u\n@v"},
		{Host: "example.com", Username: "u", Port: 70000},
		{Host: "example.com", Username: "u", Port: -1},
	}
	for i, s := range cases {
		if _, err := db.UpsertSite(s); err == nil {
			t.Fatalf("case %d (%+v): expected validation error", i, s)
		}
	}
	sites, err := db.ListSites()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(sites) != 0 {
		t.Fatalf("invalid sites persisted: %d", len(sites))
	}
}

func TestUpsertSiteDefaultsPortAndTrimsFields(t *testing.T) {
	db := openTestDB(t)
	saved, err := db.UpsertSite(Site{Name: "n", Host: " example.com ", Username: " u "})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if saved.Host != "example.com" || saved.Username != "u" || saved.Port != 22 {
		t.Fatalf("unexpected normalization: %+v", saved)
	}
	loaded, err := db.GetSite(saved.ID)
	if err != nil || loaded.DefaultRemoteDir != "" {
		t.Fatalf("omitted directory = %q (err %v), want empty", loaded.DefaultRemoteDir, err)
	}
}

func TestUpsertSitePreservesUsernameWithClusterSuffix(t *testing.T) {
	db := openTestDB(t)
	const username = "user@cluster"
	saved, err := db.UpsertSite(Site{Name: "cluster", Host: "gateway.example.com", Username: username})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	loaded, err := db.GetSite(saved.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if saved.Username != username || loaded.Username != username {
		t.Fatalf("username changed: saved %q, loaded %q, want %q", saved.Username, loaded.Username, username)
	}
}

func TestPasswordS2SConsentFollowsTheSavedSSHIdentities(t *testing.T) {
	db := openTestDB(t)
	initiator, err := db.UpsertSite(Site{Host: "compute.example", Username: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := db.UpsertSite(Site{Host: "storage.example", Username: "owner", S2SPasswordInitiatorID: initiator.ID})
	if err != nil {
		t.Fatal(err)
	}
	initiator.S2SPasswordInitiatorID = peer.ID
	initiator, err = db.UpsertSite(initiator)
	if err != nil {
		t.Fatal(err)
	}
	peer.Name = "Renamed site"
	peer, err = db.UpsertSite(peer)
	if err != nil || peer.S2SPasswordInitiatorID != initiator.ID {
		t.Fatalf("renaming changed the consent: %+v, err=%v", peer, err)
	}
	peer.Port = 2222
	peer, err = db.UpsertSite(peer)
	if err != nil || peer.S2SPasswordInitiatorID != "" {
		t.Fatalf("changing SSH identity kept the consent attached to the site: %+v, err=%v", peer, err)
	}
	initiator, err = db.GetSite(initiator.ID)
	if err != nil || initiator.S2SPasswordInitiatorID != "" {
		t.Fatalf("changing SSH identity kept the consent as initiator: %+v, err=%v", initiator, err)
	}
	peer.S2SPasswordInitiatorID = peer.ID
	if _, err := db.UpsertSite(peer); err == nil {
		t.Fatal("the credential owner was accepted as its own initiator")
	}
}
