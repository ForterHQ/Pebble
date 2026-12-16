package auth

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
)

// DeviceInfo is client supplied descriptive metadata plus a random installation
// identifier. The identifier groups sessions; it is not an authentication proof.
type DeviceInfo struct {
	ID         string `json:"device_id" db:"device_id"`
	Platform   string `json:"device_platform" db:"platform"`
	Model      string `json:"device_model" db:"model"`
	OSVersion  string `json:"device_os_version" db:"os_version"`
	AppVersion string `json:"app_version" db:"app_version"`
	AppBuild   string `json:"app_build" db:"app_build"`
}

type RegisteredDevice struct {
	ID         string `json:"id" db:"id"`
	UserID     string `json:"user_id" db:"user_id"`
	Platform   string `json:"platform" db:"platform"`
	Model      string `json:"model" db:"model"`
	OSVersion  string `json:"os_version" db:"os_version"`
	AppVersion string `json:"app_version" db:"app_version"`
	AppBuild   string `json:"app_build" db:"app_build"`
	FirstSeen  int64  `json:"first_seen_at" db:"first_seen_at"`
	LastSeen   int64  `json:"last_seen_at" db:"last_seen_at"`
	LastIP     string `json:"last_ip" db:"last_ip"`
	UserAgent  string `json:"user_agent" db:"user_agent"`
	Sessions   int    `json:"session_count" db:"session_count"`
}

var deviceIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89aAbB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)

func (d DeviceInfo) validate() error {
	if !deviceIDPattern.MatchString(d.ID) || len(d.Platform) > 32 || len(d.Model) > 128 || len(d.OSVersion) > 64 || len(d.AppVersion) > 64 || len(d.AppBuild) > 64 {
		return errors.New("设备信息无效，请更新客户端")
	}
	if strings.TrimSpace(d.Platform) == "" {
		return errors.New("设备平台不能为空")
	}
	return nil
}

func (s *Service) registerDevice(app core.App, user string, info DeviceInfo, ip, userAgent string) (string, error) {
	if err := info.validate(); err != nil {
		return "", err
	}
	fingerprint := hash(info.ID)
	now := time.Now().Unix()
	candidate := random(24)
	_, err := app.DB().NewQuery(`INSERT INTO _auth_devices(id,user_id,device_key_hash,platform,model,os_version,app_version,app_build,first_seen_at,last_seen_at,last_ip,user_agent) VALUES({:id},{:user},{:key},{:platform},{:model},{:os},{:version},{:build},{:now},{:now},{:ip},{:ua}) ON CONFLICT(user_id,device_key_hash) DO UPDATE SET platform=excluded.platform,model=excluded.model,os_version=excluded.os_version,app_version=excluded.app_version,app_build=excluded.app_build,last_seen_at=excluded.last_seen_at,last_ip=excluded.last_ip,user_agent=excluded.user_agent`).Bind(dbx.Params{"id": candidate, "user": user, "key": fingerprint, "platform": info.Platform, "model": info.Model, "os": info.OSVersion, "version": info.AppVersion, "build": info.AppBuild, "now": now, "ip": ip, "ua": userAgent}).Execute()
	if err != nil {
		return "", fmt.Errorf("upsert device: %w", err)
	}
	var id string
	err = app.DB().NewQuery(`SELECT id FROM _auth_devices WHERE user_id={:user} AND device_key_hash={:key}`).Bind(dbx.Params{"user": user, "key": fingerprint}).Row(&id)
	return id, err
}

func loadDevices(app core.App, user string) ([]RegisteredDevice, error) {
	devices := []RegisteredDevice{}
	err := app.DB().NewQuery(`SELECT d.id,d.user_id,d.platform,d.model,d.os_version,d.app_version,d.app_build,d.first_seen_at,d.last_seen_at,COALESCE(d.last_ip,'') AS last_ip,COALESCE(d.user_agent,'') AS user_agent,(SELECT count(*) FROM _auth_sessions s WHERE s.device_id=d.id AND s.revoked_at IS NULL) AS session_count FROM _auth_devices d WHERE d.user_id={:u} ORDER BY d.last_seen_at DESC`).Bind(dbx.Params{"u": user}).All(&devices)
	return devices, err
}
