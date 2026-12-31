package models

// Common field builders to reduce duplication in smtp_providers.go

// FromEmailField creates a standard "from_email" field
func FromEmailField(placeholder, description string) SMTPProviderField {
	if placeholder == "" {
		placeholder = DefaultFromEmail
	}
	if description == "" {
		description = DefaultFromDescription
	}
	return SMTPProviderField{
		Key:         "from_email",
		Label:       "From Email Address",
		Type:        "email",
		Required:    true,
		Placeholder: placeholder,
		Description: description,
	}
}

// UsernameField creates a standard "username" field
func UsernameField(label, placeholder, description string) SMTPProviderField {
	if label == "" {
		label = "Username"
	}
	return SMTPProviderField{
		Key:         "username",
		Label:       label,
		Type:        "text",
		Required:    true,
		Placeholder: placeholder,
		Description: description,
	}
}

// EmailUsernameField creates a username field that expects an email
func EmailUsernameField(label, placeholder, description string) SMTPProviderField {
	if label == "" {
		label = "Email Address"
	}
	return SMTPProviderField{
		Key:         "username",
		Label:       label,
		Type:        "email",
		Required:    true,
		Placeholder: placeholder,
		Description: description,
	}
}

// PasswordField creates a standard "password" field
func PasswordField(label, description string) SMTPProviderField {
	if label == "" {
		label = "Password"
	}
	return SMTPProviderField{
		Key:         "password",
		Label:       label,
		Type:        "password",
		Required:    true,
		Description: description,
	}
}

// APIKeyPasswordField creates a password field for API keys
func APIKeyPasswordField(label, placeholder, description string) SMTPProviderField {
	if label == "" {
		label = "API Key"
	}
	return SMTPProviderField{
		Key:         "password",
		Label:       label,
		Type:        "password",
		Required:    true,
		Placeholder: placeholder,
		Description: description,
	}
}

// FixedUsernameField creates a username field with a fixed default value
func FixedUsernameField(label, defaultValue, description string) SMTPProviderField {
	return SMTPProviderField{
		Key:         "username",
		Label:       label,
		Type:        "text",
		Required:    true,
		Placeholder: defaultValue,
		Description: description,
		Default:     defaultValue,
	}
}

// APITokenUsernameField creates a username field for API tokens (password type)
func APITokenUsernameField(label, description string) SMTPProviderField {
	return SMTPProviderField{
		Key:         "username",
		Label:       label,
		Type:        "password",
		Required:    true,
		Description: description,
	}
}

// APITokenPasswordField creates a password field for API tokens
func APITokenPasswordField(label, description string) SMTPProviderField {
	return SMTPProviderField{
		Key:         "password",
		Label:       label,
		Type:        "password",
		Required:    true,
		Description: description,
	}
}

// RegionField creates a region field (for AWS SES)
func RegionField(label, defaultValue, description string) SMTPProviderField {
	return SMTPProviderField{
		Key:         "region",
		Label:       label,
		Type:        "text",
		Required:    true,
		Placeholder: defaultValue,
		Description: description,
		Default:     defaultValue,
	}
}

// StandardSMTPFields returns the most common field set for SMTP providers
// (from_email, username as email, password)
func StandardSMTPFields(emailPlaceholder, emailDescription string) []SMTPProviderField {
	if emailPlaceholder == "" {
		emailPlaceholder = "your-email@example.com"
	}
	if emailDescription == "" {
		emailDescription = "Your email address (same as username)"
	}

	return []SMTPProviderField{
		FromEmailField(emailPlaceholder, emailDescription),
		EmailUsernameField("Email Address", emailPlaceholder, "Your email address"),
		PasswordField("Password", "Your account password"),
	}
}

// AppPasswordSMTPFields returns fields for SMTP providers requiring app passwords
func AppPasswordSMTPFields(emailPlaceholder, providerName string) []SMTPProviderField {
	return []SMTPProviderField{
		FromEmailField(emailPlaceholder, "Your "+providerName+" email address (same as username)"),
		EmailUsernameField(providerName+" Email", emailPlaceholder, "Your "+providerName+" email address"),
		PasswordField("App Password", "Use an App Password for security"),
	}
}

// zohoFields asks which of Zoho's servers an account is on. Each data center
// and plan has its own, and the others refuse the login. Canada is on
// zohocloud.ca. The zoho.ca servers belong to someone else.
func zohoFields() []SMTPProviderField {
	return []SMTPProviderField{
		FromEmailField("you@yourdomain.com", ""),
		{Key: "region", Label: "Zoho region", Type: "select", Required: true, Description: "Look at the address when you read your mail, such as mail.zoho.in.",
			Options: []SMTPFieldOption{
				{"zohocloud.ca", "Canada (zohocloud.ca)"}, {"zoho.com.au", "Australia (zoho.com.au)"}, {"zoho.com.cn", "China (zoho.com.cn)"}, {"zoho.eu", "Europe (zoho.eu)"},
				{"zoho.in", "India (zoho.in)"}, {"zoho.jp", "Japan (zoho.jp)"}, {"zoho.sa", "Saudi Arabia (zoho.sa)"}, {"zoho.ae", "United Arab Emirates (zoho.ae)"},
				{"zoho.uk", "United Kingdom (zoho.uk)"}, {"zoho.com", "United States and others (zoho.com)"},
			}},
		{Key: "plan", Label: "Zoho plan", Type: "select", Required: true, Description: "Some free accounts can't be used by other apps.",
			Options: []SMTPFieldOption{{"smtppro", "Paid, with your own domain"}, {"smtp", "Free or personal"}}},
		EmailUsernameField("Zoho email address", "you@yourdomain.com", "The full address you sign in with"),
		PasswordField("Password", "Use an app password if two-factor sign-in is on"),
	}
}
