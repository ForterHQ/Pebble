package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"image/jpeg"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/filesystem"
)

const maxAvatarBytes = 1 << 20
const maxAvatarSide = 768

func (s *Service) updateProfile(re *core.RequestEvent) error {
	var req struct {
		RemoveAvatar bool           `json:"remove_avatar"`
		Name         *string        `json:"name"`
		AvatarJPEG   []byte         `json:"avatar_jpeg"`
		Extra        map[string]any `json:"extra"`
	}
	if readJSON(re, &req, 2<<20) != nil || (req.RemoveAvatar && req.AvatarJPEG != nil) || (!req.RemoveAvatar && req.Name == nil && req.AvatarJPEG == nil && len(req.Extra) == 0) {
		return fail(re, 400, "INVALID_INPUT", "个人资料格式无效")
	}
	if req.Extra != nil {
		raw, err := json.Marshal(req.Extra)
		if err != nil || len(raw) > 256<<10 {
			return fail(re, 400, "INVALID_INPUT", "扩展资料不能超过 256 KB")
		}
	}
	record, err := re.App.FindRecordById("users", re.Auth.Id)
	if err != nil {
		return err
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" || utf8.RuneCountInString(name) > 255 {
			return fail(re, 400, "INVALID_INPUT", "昵称需为 1 至 255 个字符")
		}
		record.Set("name", name)
	}
	if err := setUserExtra(record, req.Extra); err != nil {
		return fail(re, 400, "INVALID_INPUT", err.Error())
	}
	if req.RemoveAvatar {
		record.Set("avatar", "")
	}
	if req.AvatarJPEG != nil {
		file, err := profileAvatar(req.AvatarJPEG)
		if err != nil {
			return fail(re, 400, "INVALID_AVATAR", err.Error())
		}
		record.Set("avatar", file)
	}
	if err := re.App.Save(record); err != nil {
		return fail(re, 400, "SAVE_FAILED", "个人资料保存失败，请检查扩展字段的格式")
	}
	return re.JSON(200, s.userView(re.App, re.Get("authSession").(Session), record))
}

func profileAvatar(data []byte) (*filesystem.File, error) {
	if len(data) == 0 || len(data) > maxAvatarBytes {
		return nil, errors.New("头像大小须在 1 MB 以内")
	}
	config, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width > maxAvatarSide || config.Height > maxAvatarSide {
		return nil, errors.New("请上传分辨率在 768 × 768 以内的 JPEG 头像")
	}
	picture, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("无法读取头像")
	}
	var clean bytes.Buffer
	if err := jpeg.Encode(&clean, picture, &jpeg.Options{Quality: 85}); err != nil {
		return nil, errors.New("无法处理头像")
	}
	return filesystem.NewFileFromBytes(clean.Bytes(), "avatar.jpg")
}

func (s *Service) serveAvatar(re *core.RequestEvent) error {
	avatar := re.Auth.GetString("avatar")
	if avatar == "" {
		return fail(re, 404, "AVATAR_NOT_FOUND", "尚未设置头像")
	}
	fs, err := re.App.NewFilesystem()
	if err != nil {
		return err
	}
	defer fs.Close()
	if err := fs.Serve(re.Response, re.Request, path.Join(re.Auth.BaseFilesPath(), avatar), avatar); err != nil {
		return fail(re, 404, "AVATAR_NOT_FOUND", "头像文件不存在")
	}
	return nil
}
