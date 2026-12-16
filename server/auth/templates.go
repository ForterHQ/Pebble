package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/mailer"
	"github.com/pocketbase/dbx"
	"pebble/server/auth/challenge"
	"pebble/server/auth/delivery"
)

type Template struct {
	ID         string `db:"id" json:"id"`
	Purpose    string `db:"purpose" json:"purpose"`
	Locale     string `db:"locale" json:"locale"`
	Channel    string `db:"channel" json:"channel"`
	Region     string `db:"region" json:"region"`
	Provider   string `db:"provider_key" json:"provider_key"`
	Version    int    `db:"version" json:"version"`
	State      string `db:"state" json:"-"`
	Subject    string `db:"subject" json:"subject"`
	Body       string `db:"body" json:"body"`
	ProviderID string `db:"provider_template_id" json:"provider_template_id"`
	ParamOrder string `db:"param_order" json:"param_order"`
}

const templateColumns = `id,purpose,locale,channel,region,provider_key,version,COALESCE(subject,'') AS subject,COALESCE(body,'') AS body,COALESCE(provider_template_id,'') AS provider_template_id,COALESCE(param_order,'') AS param_order`

func (s *Service) initTemplates(app core.App) error {
	return app.RunInTransaction(func(tx core.App) error {
		for _, row := range defaultTemplates() {
			_, err := tx.DB().NewQuery(`INSERT INTO _auth_templates(id,purpose,locale,channel,region,provider_key,version,state,subject,body,provider_template_id,param_order,updated_at) VALUES({:id},{:purpose},{:locale},{:channel},{:region},{:provider},1,'published',{:subject},{:body},'',{:order},{:now}) ON CONFLICT DO NOTHING`).Bind(dbx.Params{"id": row.ID, "purpose": row.Purpose, "locale": row.Locale, "channel": row.Channel, "region": row.Region, "provider": row.Provider, "subject": row.Subject, "body": row.Body, "order": row.ParamOrder, "now": time.Now().Unix()}).Execute()
			if err != nil {
				return err
			}
		}
		// Promote the latest saved draft left by older builds; the editor no longer
		// distinguishes between saving and publishing.
		if _, err := tx.DB().NewQuery(`UPDATE _auth_templates AS active SET state='archived'
			WHERE active.state='published' AND EXISTS (SELECT 1 FROM _auth_templates AS newer
			WHERE newer.purpose=active.purpose AND newer.locale=active.locale AND newer.channel=active.channel
			AND newer.region=active.region AND newer.provider_key=active.provider_key AND newer.state='draft' AND newer.version>active.version)`).Execute(); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery(`UPDATE _auth_templates AS latest SET state='published'
			WHERE latest.state='draft' AND latest.version=(SELECT MAX(draft.version) FROM _auth_templates AS draft
			WHERE draft.purpose=latest.purpose AND draft.locale=latest.locale AND draft.channel=latest.channel
			AND draft.region=latest.region AND draft.provider_key=latest.provider_key)
			AND NOT EXISTS (SELECT 1 FROM _auth_templates AS active WHERE active.purpose=latest.purpose
			AND active.locale=latest.locale AND active.channel=latest.channel AND active.region=latest.region
			AND active.provider_key=latest.provider_key AND active.state='published')`).Execute(); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery(`UPDATE _auth_templates AS old SET state='archived' WHERE old.state='draft'`).Execute()
		return err
	})
}

var notificationVariable = regexp.MustCompile(`\{\{[^{}]*\}\}`)

func render(text string, values map[string]string) (string, error) {
	valid := true
	check := notificationVariable.ReplaceAllStringFunc(text, func(match string) string {
		key := strings.TrimSpace(match[2 : len(match)-2])
		if key != "PRODUCT_NAME" && key != "CODE" && key != "EXPIRES_MINUTES" && key != "ALERT_INFO" {
			valid = false
		}
		return ""
	})
	if !valid || strings.Contains(check, "{{") || strings.Contains(check, "}}") {
		return "", errors.New("模板变量无效")
	}
	output := notificationVariable.ReplaceAllStringFunc(text, func(match string) string { return values[strings.TrimSpace(match[2:len(match)-2])] })
	if len(output) > 65536 {
		return "", errors.New("模板输出过大")
	}
	return output, nil
}

func (s *Service) messageTemplate(app core.App, purpose, locale, channel string) (Template, error) {
	var fallback string
	if err := app.DB().NewQuery(`SELECT default_locale FROM _auth_settings WHERE id='default'`).Row(&fallback); err != nil {
		return Template{}, err
	}
	for _, lang := range []string{canonicalNotificationLocale(locale), strings.Split(locale, "-")[0], fallback, "zh-CN", "en"} {
		var row Template
		err := app.DB().NewQuery(`SELECT ` + templateColumns + ` FROM _auth_templates WHERE purpose={:p} AND locale={:l} AND channel={:c} AND state='published'
			AND (channel='email' OR (region='+86' AND provider_key='tencent_sms' AND provider_template_id<>'')) LIMIT 1`).Bind(dbx.Params{"p": purpose, "l": lang, "c": channel}).One(&row)
		if err == nil {
			return row, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Template{}, err
		}
	}
	return Template{}, errors.New("缺少可用的通知模板")
}
func (s *Service) deliver(app core.App, req codeRequest, proof challenge.Proof) error {
	p, err := s.policy(app)
	if err != nil {
		return err
	}
	values := map[string]string{"PRODUCT_NAME": productName(app, req.Locale), "CODE": proof.Code, "EXPIRES_MINUTES": fmt.Sprint((p.CodeSeconds + 59) / 60)}
	if req.Channel == "email" {
		row, err := s.messageTemplate(app, req.Purpose, req.Locale, "email")
		if err != nil {
			return err
		}
		if !hasTemplateVariable(row.Body, "CODE") {
			return errors.New("验证码模板正文缺少 CODE，请在后台修正后保存")
		}
		values["PRODUCT_NAME"] = productName(app, row.Locale)
		subject, err := render(row.Subject, values)
		if err != nil {
			return err
		}
		body, err := render(row.Body, values)
		if err != nil {
			return err
		}
		// Pebble selects SMTP when configured and the system sendmail command
		// otherwise, preserving the original delivery behavior.
		return app.NewMailClient().Send(&mailer.Message{From: mail.Address{Name: notificationSenderName(app, row.Locale), Address: app.Settings().Meta.SenderAddress}, To: []mail.Address{{Address: req.Target}}, Subject: subject, Text: body})
	}
	provider, err := s.provider(app, "tencent_sms")
	if err != nil {
		return err
	}
	secret, err := s.secret(provider)
	if err != nil {
		return err
	}
	row, err := s.messageTemplate(app, req.Purpose, req.Locale, "phone")
	if err != nil {
		return err
	}
	values["PRODUCT_NAME"] = productName(app, row.Locale)
	if row.Region != "+86" || row.Provider != "tencent_sms" {
		return errors.New("缺少该地区获审的短信模板")
	}
	var order []string
	if json.Unmarshal([]byte(row.ParamOrder), &order) != nil {
		return errors.New("短信参数顺序无效")
	}
	params := []string{}
	for _, key := range order {
		v, ok := values[key]
		if !ok {
			return errors.New("短信参数无效")
		}
		params = append(params, v)
	}
	sender := delivery.Tencent{SecretID: provider.String("secret_id"), SecretKey: secret, AppID: provider.String("app_id"), SignName: provider.String("sign_name"), Region: provider.String("region")}
	return sender.Send(context.Background(), req.Target, row.ProviderID, params)
}
func (s *Service) notifySecurity(app core.App, user string) {
	ids := []Identity{}
	if app.DB().NewQuery(`SELECT provider,subject_normalized FROM _auth_identities WHERE user_id={:u} AND disabled_at IS NULL AND provider='email'`).Bind(dbx.Params{"u": user}).All(&ids) != nil {
		return
	}
	for _, i := range ids {
		row, err := s.messageTemplate(app, "security", "", "email")
		if err != nil {
			continue
		}
		values := map[string]string{"PRODUCT_NAME": productName(app, row.Locale)}
		subject, _ := render(row.Subject, values)
		body, _ := render(row.Body, values)
		if smtpEnabled(app.Settings()) {
			_ = app.NewMailClient().Send(&mailer.Message{From: mail.Address{Name: notificationSenderName(app, row.Locale), Address: app.Settings().Meta.SenderAddress}, To: []mail.Address{{Address: i.Subject}}, Subject: subject, Text: body})
		}
	}
}

func hasTemplateVariable(text, key string) bool {
	for _, v := range notificationVariable.FindAllString(text, -1) {
		if strings.TrimSpace(v[2:len(v)-2]) == key {
			return true
		}
	}
	return false
}

func canonicalNotificationLocale(locale string) string {
	if matched, ok := matchNotificationLocale(locale, ""); ok {
		return matched
	}
	return strings.ToLower(strings.ReplaceAll(locale, "_", "-"))
}
