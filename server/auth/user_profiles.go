package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path"
	"regexp"
	"time"

	"github.com/pebble/pebble/core"
)

const maxProfileLookup = 50

var profileID = regexp.MustCompile(`^[a-z0-9]{1,64}$`)
var profileVersion = regexp.MustCompile(`^[a-f0-9]{64}$`)

type displayProfile struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	AvatarPath    string `json:"avatarPath,omitempty"`
	AvatarVersion string `json:"avatarVersion,omitempty"`
	Version       string `json:"version"`
	AvatarURL     string `json:"avatar_url,omitempty"`
}

func profileDigest(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func displayUser(record *core.Record) displayProfile {
	profile := displayProfile{ID: record.Id, Name: record.GetString("name")}
	if file := record.GetString("avatar"); file != "" {
		profile.AvatarVersion = profileDigest([]byte(file))
		profile.AvatarPath = "api/auth/v1/users/" + profile.ID + "/avatar/" + profile.AvatarVersion
	}
	fields, _ := json.Marshal(profile)
	profile.Version = profileDigest(fields)
	return profile
}

func canReadDisplayProfile(actor, target *core.Record) bool {
	return actor != nil && target != nil && target.GetString("status") == "active" &&
		(actor.Id == target.Id || (actor.GetString("account_type") == "registered" &&
			target.GetString("account_type") == "registered"))
}

func (s *Service) allowProfileRead(e *core.RequestEvent) bool {
	return s.limit(e.Auth.Id, "user_profiles", 180, time.Minute)
}

func (s *Service) readUserProfile(e *core.RequestEvent) error {
	if !s.allowProfileRead(e) {
		return fail(e, http.StatusTooManyRequests, "RATE_LIMITED", "查询过于频繁，请稍后重试")
	}
	id := e.Request.PathValue("id")
	if !profileID.MatchString(id) {
		return fail(e, http.StatusBadRequest, "INVALID_INPUT", "用户 ID 格式无效")
	}
	rows, err := e.App.FindRecordsByIds("users", []string{id})
	if err != nil {
		return err
	}
	var profile *displayProfile
	if len(rows) == 1 && canReadDisplayProfile(e.Auth, rows[0]) {
		value := displayUser(rows[0])
		value.AvatarURL = s.avatarURL(e.Get("authSession").(Session), rows[0])
		profile = &value
	}
	return e.JSON(http.StatusOK, map[string]any{"profile": profile})
}

func (s *Service) lookupUserProfiles(e *core.RequestEvent) error {
	if !s.allowProfileRead(e) {
		return fail(e, http.StatusTooManyRequests, "RATE_LIMITED", "查询过于频繁，请稍后重试")
	}
	var input struct {
		Users []struct {
			ID      string `json:"id"`
			Version string `json:"version,omitempty"`
		} `json:"users"`
	}
	if readJSON(e, &input, 8192) != nil || len(input.Users) == 0 || len(input.Users) > maxProfileLookup {
		return fail(e, http.StatusBadRequest, "INVALID_INPUT", "每次查询需要 1 至 50 个用户")
	}
	ids := make([]string, 0, len(input.Users))
	for _, user := range input.Users {
		if !profileID.MatchString(user.ID) || (user.Version != "" && !profileVersion.MatchString(user.Version)) {
			return fail(e, http.StatusBadRequest, "INVALID_INPUT", "用户 ID 或资料版本格式无效")
		}
		ids = append(ids, user.ID)
	}
	rows, err := e.App.FindRecordsByIds("users", ids)
	if err != nil {
		return err
	}
	visible := make(map[string]displayProfile, len(rows))
	for _, row := range rows {
		if canReadDisplayProfile(e.Auth, row) {
			profile := displayUser(row)
			profile.AvatarURL = s.avatarURL(e.Get("authSession").(Session), row)
			visible[row.Id] = profile
		}
	}
	type result struct {
		ID      string          `json:"id"`
		Status  string          `json:"status"`
		Profile *displayProfile `json:"profile,omitempty"`
	}
	results := make([]result, 0, len(ids))
	for _, user := range input.Users {
		profile, present := visible[user.ID]
		switch {
		case !present:
			results = append(results, result{ID: user.ID, Status: "unavailable"})
		case user.Version == profile.Version && (profile.AvatarURL == "" || e.Request.Header.Get("X-Pebble-Profile-URL") != "1"):
			results = append(results, result{ID: user.ID, Status: "unchanged"})
		default:
			results = append(results, result{ID: user.ID, Status: "updated", Profile: &profile})
		}
	}
	return e.JSON(http.StatusOK, map[string]any{"users": results})
}

func (s *Service) readUserAvatar(e *core.RequestEvent) error {
	id, version := e.Request.PathValue("id"), e.Request.PathValue("version")
	return s.serveDisplayAvatar(e, e.Auth, id, version)
}

func (s *Service) serveDisplayAvatar(e *core.RequestEvent, actor *core.Record, id, version string) error {
	missing := func() error {
		return fail(e, http.StatusNotFound, "AVATAR_NOT_FOUND", "头像不可用")
	}
	if !profileID.MatchString(id) || !profileVersion.MatchString(version) {
		return missing()
	}
	rows, err := e.App.FindRecordsByIds("users", []string{id})
	if err != nil {
		return err
	}
	if len(rows) != 1 || !canReadDisplayProfile(actor, rows[0]) {
		return missing()
	}
	record := rows[0]
	filename := record.GetString("avatar")
	if filename == "" || profileDigest([]byte(filename)) != version {
		return missing()
	}
	fs, err := e.App.NewFilesystem()
	if err != nil {
		return err
	}
	defer fs.Close()
	if err := fs.Serve(e.Response, e.Request, path.Join(record.BaseFilesPath(), filename), filename); err != nil {
		return missing()
	}
	return nil
}
