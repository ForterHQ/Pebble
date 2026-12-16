// Package delivery implements provider transports without vendor SDKs.
package delivery

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Tencent struct {
	SecretID, SecretKey, AppID, SignName, Region string
	Client                                       *http.Client
}

func sha(s string) string { v := sha256.Sum256([]byte(s)); return hex.EncodeToString(v[:]) }
func mac(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(s))
	return h.Sum(nil)
}
func (t Tencent) Send(ctx context.Context, phone, template string, params []string) error {
	if !strings.HasPrefix(phone, "+86") || template == "" || t.SecretID == "" || t.SecretKey == "" || t.AppID == "" || t.SignName == "" {
		return errors.New("腾讯云短信配置不完整或号码不在 +86 范围")
	}
	payload, err := json.Marshal(map[string]any{"PhoneNumberSet": []string{phone}, "SmsSdkAppId": t.AppID, "SignName": t.SignName, "TemplateId": template, "TemplateParamSet": params})
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	date := now.Format("2006-01-02")
	timestamp := strconv.FormatInt(now.Unix(), 10)
	canonical := "POST\n/\n\ncontent-type:application/json; charset=utf-8\nhost:sms.tencentcloudapi.com\nx-tc-action:sendsms\n\ncontent-type;host;x-tc-action\n" + sha(string(payload))
	scope := date + "/sms/tc3_request"
	toSign := "TC3-HMAC-SHA256\n" + timestamp + "\n" + scope + "\n" + sha(canonical)
	key := mac([]byte("TC3"+t.SecretKey), date)
	key = mac(key, "sms")
	key = mac(key, "tc3_request")
	sig := hex.EncodeToString(mac(key, toSign))
	request, err := http.NewRequestWithContext(ctx, "POST", "https://sms.tencentcloudapi.com/", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	request.Header.Set("X-TC-Action", "SendSms")
	request.Header.Set("X-TC-Version", "2021-01-11")
	request.Header.Set("X-TC-Timestamp", timestamp)
	region := t.Region
	if region == "" {
		region = "ap-guangzhou"
	}
	request.Header.Set("X-TC-Region", region)
	request.Header.Set("Authorization", "TC3-HMAC-SHA256 Credential="+t.SecretID+"/"+scope+", SignedHeaders=content-type;host;x-tc-action, Signature="+sig)
	client := t.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	response, err := client.Do(request)
	if err != nil {
		return errors.New("短信请求未获得确定结果")
	}
	defer response.Body.Close()
	var result struct {
		Response struct {
			Error         *struct{ Code string }
			SendStatusSet []struct{ Code string }
		}
	}
	if err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&result); err != nil {
		return errors.New("短信服务响应无效")
	}
	if response.StatusCode != 200 || result.Response.Error != nil || len(result.Response.SendStatusSet) != 1 || result.Response.SendStatusSet[0].Code != "Ok" {
		return fmt.Errorf("短信服务未受理请求")
	}
	return nil
}
