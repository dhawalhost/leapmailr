package database

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/dhawalhost/leapmailr/models"
)

// starter is a template that people can copy and change. The HTML and plain
// text versions are built from the same parts, so they can't drift apart.
type starter struct {
	name     string
	oldName  string // Name used before, so the saved row is updated in place.
	about    string
	category string
	subject  string
	title    string
	intro    []string
	details  [][2]string
	button   [2]string // Label and link.
	outro    []string
	footer   string
}

var starters = []starter{
	{
		name: "Welcome", oldName: "Welcome Email - Simple", about: "For someone who just signed up", category: "transactional",
		subject: "Welcome to {{.app_name}}", title: "Welcome to {{.app_name}}",
		intro:  []string{"Hi {{.name}},", "Your account is ready. Your dashboard is the best place to start."},
		button: [2]string{"Open your dashboard", "{{.dashboard_url}}"},
		outro:  []string{"If you get stuck, reply to this email."},
		footer: "You get this email because you created an account at {{.app_name}}.",
	},
	{
		name: "Password reset", oldName: "Password Reset", about: "A link to choose a new password", category: "transactional",
		subject: "Reset your {{.app_name}} password", title: "Reset your password",
		intro:  []string{"Hi {{.name}},", "Someone asked to reset the password of your {{.app_name}} account. Use this link to choose a new one. It works for {{.expiry_hours}} hours."},
		button: [2]string{"Choose a new password", "{{.reset_url}}"},
		outro:  []string{"If it wasn't you, ignore this email. Your password stays the same."},
		footer: "Sent by {{.app_name}}.",
	},
	{
		name: "Order confirmation", oldName: "Order Confirmation", about: "Sent right after a purchase", category: "transactional",
		subject: "Your order {{.order_number}}", title: "We have your order",
		intro:   []string{"Hi {{.customer_name}},", "Thank you for your order. We'll email you again when it ships."},
		details: [][2]string{{"Order", "{{.order_number}}"}, {"Date", "{{.order_date}}"}, {"Ship to", "{{.shipping_address}}"}, {"Paid with", "{{.payment_method}}"}, {"Total", "{{.total_amount}}"}},
		button:  [2]string{"View your order", "{{.order_url}}"},
		footer:  "Questions? Write to {{.support_email}}. {{.company_name}}",
	},
	{
		name: "Team invitation", oldName: "Team Invitation", about: "Asks someone to join a workspace", category: "notification",
		subject: "{{.inviter_name}} invited you to {{.workspace_name}}", title: "Join {{.workspace_name}}",
		intro:  []string{"{{.inviter_name}} ({{.inviter_email}}) invited you to work together in {{.workspace_name}} on {{.app_name}}. Your role will be {{.role}}."},
		button: [2]string{"Accept invitation", "{{.invitation_url}}"},
		outro:  []string{"The invitation ends in {{.expiry_days}} days. If you don't know {{.inviter_name}}, ignore this email."},
		footer: "Sent by {{.app_name}}.",
	},
	{
		name: "Newsletter", oldName: "Newsletter - Modern", about: "One main story and a link", category: "newsletter",
		subject: "{{.newsletter_title}}, {{.month}}", title: "{{.featured_title}}",
		intro:  []string{"{{.featured_content}}"},
		button: [2]string{"Read more", "{{.featured_url}}"},
		footer: "{{.newsletter_title}}, {{.month}}.",
	},
	{
		name: "Contact form message", oldName: "Simple Contact Form", about: "Sends you what a visitor wrote", category: "contact_form",
		subject: "Message from {{.name}}", title: "Message from {{.name}}",
		intro:   []string{"{{.message}}"},
		details: [][2]string{{"Email", "{{.email}}"}},
		footer:  "Sent from the contact form on your website.",
	},
	{
		name: "Business inquiry", oldName: "Business Contact Form", about: "A contact form with company and phone", category: "contact_form",
		subject: "Inquiry from {{.company}}", title: "Inquiry from {{.company}}",
		intro:   []string{"{{.message}}"},
		details: [][2]string{{"Name", "{{.name}}"}, {"Company", "{{.company}}"}, {"Email", "{{.email}}"}, {"Phone", "{{.phone}}"}},
		footer:  "Sent from the contact form on your website.",
	},
	{
		name: "Message received", oldName: "Thank You - Auto Reply", about: "Tells people you got their message", category: "auto_reply",
		subject: "We got your message", title: "We got your message",
		intro:  []string{"Hi {{.name}},", "Thank you for writing to {{.company_name}}. We usually reply within {{.response_time}} hours."},
		outro:  []string{"If you forgot something, reply to this email."},
		footer: "{{.company_name}}",
	},
}

// html uses tables and inline styles, because many mail apps ignore the rest.
func (s starter) html() string {
	var b strings.Builder
	paragraphs := func(list []string) {
		for _, p := range list {
			fmt.Fprintf(&b, "\n          <p style=\"margin:0 0 16px;\">%s</p>", p)
		}
	}
	fmt.Fprintf(&b, `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>%s</title>
</head>
<body style="margin:0;padding:0;background:#f4f6f5;">
  <table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:#f4f6f5;">
    <tr><td align="center" style="padding:32px 16px;">
      <table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="max-width:560px;background:#ffffff;border:1px solid #dbe1de;border-radius:12px;">
        <tr><td style="padding:32px;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;font-size:16px;line-height:1.55;color:#17211d;">
          <h1 style="margin:0 0 20px;font-size:24px;line-height:1.25;font-weight:600;">%s</h1>`, s.title, s.title)
	paragraphs(s.intro)
	if len(s.details) > 0 {
		b.WriteString("\n          <table role=\"presentation\" width=\"100%\" cellpadding=\"0\" cellspacing=\"0\" style=\"margin:8px 0 24px;border-bottom:1px solid #dbe1de;\">")
		for _, d := range s.details {
			fmt.Fprintf(&b, "\n            <tr><td width=\"110\" valign=\"top\" style=\"padding:10px 12px 10px 0;border-top:1px solid #dbe1de;color:#54615b;\">%s</td><td style=\"padding:10px 0;border-top:1px solid #dbe1de;\">%s</td></tr>", d[0], d[1])
		}
		b.WriteString("\n          </table>")
	}
	if s.button[0] != "" {
		fmt.Fprintf(&b, "\n          <p style=\"margin:24px 0;\"><a href=\"%s\" style=\"display:inline-block;padding:12px 20px;background:#17211d;color:#ffffff;text-decoration:none;border-radius:8px;font-weight:600;\">%s</a></p>", s.button[1], s.button[0])
	}
	paragraphs(s.outro)
	fmt.Fprintf(&b, `
        </td></tr>
      </table>
      <p style="max-width:560px;margin:16px 0 0;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;font-size:13px;line-height:1.5;color:#54615b;">%s</p>
    </td></tr>
  </table>
</body>
</html>
`, s.footer)
	return b.String()
}

func (s starter) text() string {
	parts := append([]string{s.title}, s.intro...)
	if len(s.details) > 0 {
		lines := make([]string, len(s.details))
		for i, d := range s.details {
			lines[i] = d[0] + ": " + d[1]
		}
		parts = append(parts, strings.Join(lines, "\n"))
	}
	if s.button[0] != "" {
		parts = append(parts, s.button[0]+":\n"+s.button[1])
	}
	return strings.Join(append(append(parts, s.outro...), s.footer), "\n\n") + "\n"
}

var placeholder = regexp.MustCompile(`\{\{\.(\w+)\}\}`)

func (s starter) variables() []string {
	names := []string{}
	for _, m := range placeholder.FindAllStringSubmatch(s.subject+s.text(), -1) {
		if !slices.Contains(names, m[1]) {
			names = append(names, m[1])
		}
	}
	return names
}

// SeedDefaultTemplates saves the starter templates, updating the ones that exist.
func SeedDefaultTemplates() error {
	for _, s := range starters {
		variables, err := json.Marshal(s.variables())
		if err != nil {
			return err
		}
		fields := map[string]any{
			"name": s.name, "description": s.about, "category": s.category, "subject": s.subject,
			"html_content": s.html(), "text_content": s.text(), "variables": string(variables), "preview_image": "",
		}
		res := DB.Model(&models.Template{}).Where("is_default AND name IN ?", []string{s.name, s.oldName}).Updates(fields)
		if res.Error != nil {
			return fmt.Errorf("starter template %q: %w", s.name, res.Error)
		}
		if res.RowsAffected > 0 {
			continue
		}
		if err := DB.Create(&models.Template{
			ID: uuid.New(), Name: s.name, Description: s.about, Category: s.category, Subject: s.subject,
			HTMLContent: s.html(), TextContent: s.text(), Variables: string(variables),
			IsDefault: true, IsPublic: true, IsActive: true, Version: 1,
		}).Error; err != nil {
			return fmt.Errorf("starter template %q: %w", s.name, err)
		}
	}
	return nil
}
