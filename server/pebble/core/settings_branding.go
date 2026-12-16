package core

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"regexp"
	"strings"
	"unicode/utf8"
)

var productLocalePattern = regexp.MustCompile(`^[a-zA-Z]{2,3}(-[a-zA-Z0-9]{2,8})*$`)

func validateProductNames(value any) error {
	names, _ := value.(map[string]string)
	if len(names) > 30 {
		return errors.New("产品名称最多配置 30 种语言")
	}
	for locale, name := range names {
		if !productLocalePattern.MatchString(locale) || utf8.RuneCountInString(name) > 255 || strings.TrimSpace(name) != name {
			return errors.New("语言代码或产品名称无效，名称最多 255 个字符")
		}
	}
	return nil
}

// Only bounded raster images can be used as administrator-supplied branding.
func validateBrandLogo(value any) error {
	logo, _ := value.(string)
	if logo == "" {
		return nil
	}
	if len(logo) > 700000 {
		return errors.New("Logo 文件不能超过 512 KB")
	}
	prefix, encoded, ok := strings.Cut(logo, ",")
	if !ok || (prefix != "data:image/png;base64" && prefix != "data:image/jpeg;base64") {
		return errors.New("Logo 仅支持 PNG 或 JPEG 图片")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) > 512*1024 {
		return errors.New("Logo 图片无效或超过 512 KB")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 2048 || cfg.Height > 2048 || "data:image/"+format+";base64" != prefix {
		return errors.New("Logo 必须是有效图片，尺寸不能超过 2048 × 2048")
	}
	return nil
}
