package app

import (
	"encoding/json"
	"time"
)

// sharedSessionJSON is the Redis-serialized form of a local session record.
type sharedSessionJSON struct {
	Username          string   `json:"username"`
	Role              string   `json:"role"`
	Permissions       []string `json:"permissions,omitempty"`
	Org               string   `json:"org,omitempty"`
	Via               string   `json:"via,omitempty"`
	CreatedAt         int64    `json:"createdAt"`
	ExpiresAt         int64    `json:"expiresAt"`
	JTI               string   `json:"jti"`
	Signed            bool     `json:"signed,omitempty"`
	IP                string   `json:"ip,omitempty"`
	UserAgent         string   `json:"ua,omitempty"`
	MFAEnrollRequired bool     `json:"mfaEnrollRequired,omitempty"`
}

func sessionToShared(rec *sessionRecord) sharedSessionJSON {
	return sharedSessionJSON{
		Username: rec.username, Role: rec.role, Permissions: append([]string(nil), rec.permissions...), Org: rec.org,
		Via: rec.via, CreatedAt: rec.createdAt, ExpiresAt: rec.expiresAt, JTI: rec.jti, Signed: rec.signed,
		IP: rec.ip, UserAgent: rec.userAgent, MFAEnrollRequired: rec.mfaEnrollRequired,
	}
}

func sharedToSession(s sharedSessionJSON) *sessionRecord {
	return &sessionRecord{
		username: s.Username, role: s.Role, permissions: append([]string(nil), s.Permissions...), org: s.Org,
		via: s.Via, createdAt: s.CreatedAt, expiresAt: s.ExpiresAt, jti: s.JTI, signed: s.Signed,
		ip: s.IP, userAgent: s.UserAgent, mfaEnrollRequired: s.MFAEnrollRequired,
	}
}

// SetSharedStore enables Redis-backed shared session metadata so local cookie sessions work across replicas.
func (a *AuthManager) SetSharedStore(ds *DistributedStore) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.shared = ds
	a.mu.Unlock()
}

func sharedSessionKey(hash string) string   { return "auth:session:" + hash }
func sharedSessionJTIKey(jti string) string { return "auth:jti:" + jti }
func sharedUserSessKey(u string) string     { return "auth:usessions:" + u }

func (a *AuthManager) putSharedSessionLocked(ds *DistributedStore, hash string, rec *sessionRecord) {
	if ds == nil || ds.Redis() == nil || rec == nil || hash == "" {
		return
	}
	ttl := rec.expiresAt - time.Now().UnixMilli()
	if ttl <= 0 {
		return
	}
	b, err := json.Marshal(sessionToShared(rec))
	if err != nil {
		return
	}
	if err := ds.SetBytes(sharedSessionKey(hash), b, ttl); err != nil {
		return
	}
	if rec.jti != "" {
		_ = ds.SetBytes(sharedSessionJTIKey(rec.jti), []byte(hash), ttl)
	}
	if rec.username != "" {
		_ = ds.Redis().SAdd(ds.Key("auth", "usessions", rec.username), hash)
	}
}

func sharedGetSession(ds *DistributedStore, hash string) (*sessionRecord, bool) {
	if ds == nil || ds.Redis() == nil || hash == "" {
		return nil, false
	}
	raw, ok, err := ds.GetBytes(sharedSessionKey(hash))
	if err != nil || !ok || len(raw) == 0 {
		return nil, false
	}
	var s sharedSessionJSON
	if json.Unmarshal(raw, &s) != nil {
		return nil, false
	}
	rec := sharedToSession(s)
	if rec.expiresAt <= time.Now().UnixMilli() {
		sharedDeleteSession(ds, hash, rec)
		return nil, false
	}
	return rec, true
}

func sharedDeleteSession(ds *DistributedStore, hash string, rec *sessionRecord) {
	if ds == nil || ds.Redis() == nil || hash == "" {
		return
	}
	_ = ds.Del(sharedSessionKey(hash))
	if rec == nil {
		if got, ok := sharedGetSessionRaw(ds, hash); ok {
			rec = got
		}
	}
	if rec != nil {
		if rec.jti != "" {
			_ = ds.Del(sharedSessionJTIKey(rec.jti))
		}
		if rec.username != "" {
			_ = ds.Redis().SRem(ds.Key("auth", "usessions", rec.username), hash)
		}
	}
}

func sharedGetSessionRaw(ds *DistributedStore, hash string) (*sessionRecord, bool) {
	raw, ok, err := ds.GetBytes(sharedSessionKey(hash))
	if err != nil || !ok || len(raw) == 0 {
		return nil, false
	}
	var s sharedSessionJSON
	if json.Unmarshal(raw, &s) != nil {
		return nil, false
	}
	return sharedToSession(s), true
}

func sharedFindSessionByJTI(ds *DistributedStore, jti string) (string, *sessionRecord, bool) {
	if ds == nil || ds.Redis() == nil || jti == "" {
		return "", nil, false
	}
	raw, ok, err := ds.GetBytes(sharedSessionJTIKey(jti))
	if err != nil || !ok || len(raw) == 0 {
		return "", nil, false
	}
	hash := string(raw)
	rec, found := sharedGetSession(ds, hash)
	if !found {
		return "", nil, false
	}
	return hash, rec, true
}

// sharedUserSessions returns active shared sessions for username keyed by token hash.
func sharedUserSessions(ds *DistributedStore, username string) map[string]*sessionRecord {
	out := map[string]*sessionRecord{}
	if ds == nil || ds.Redis() == nil || username == "" {
		return out
	}
	rc := ds.Redis()
	members, err := rc.SMembers(ds.Key("auth", "usessions", username))
	if err != nil {
		return out
	}
	now := time.Now().UnixMilli()
	for _, mb := range members {
		hash := string(mb)
		if hash == "" {
			continue
		}
		rec, ok := sharedGetSessionRaw(ds, hash)
		if !ok {
			_ = rc.SRem(ds.Key("auth", "usessions", username), hash)
			continue
		}
		if rec.expiresAt <= now {
			sharedDeleteSession(ds, hash, rec)
			continue
		}
		out[hash] = rec
	}
	return out
}

func sharedDeleteUserSessions(ds *DistributedStore, username string) {
	if ds == nil || username == "" {
		return
	}
	for hash, rec := range sharedUserSessions(ds, username) {
		sharedDeleteSession(ds, hash, rec)
	}
}

// sharedSessionAlive checks whether a session still exists in the shared store.
// On Redis errors it fails open (returns true) so a shared-state outage does not log everyone out.
func sharedSessionAlive(ds *DistributedStore, hash string) (bool, error) {
	if ds == nil || ds.Redis() == nil {
		return true, nil
	}
	raw, ok, err := ds.GetBytes(sharedSessionKey(hash))
	if err != nil {
		return true, err
	}
	if !ok || len(raw) == 0 {
		return false, nil
	}
	var s sharedSessionJSON
	if json.Unmarshal(raw, &s) != nil {
		return false, nil
	}
	return s.ExpiresAt > time.Now().UnixMilli(), nil
}
