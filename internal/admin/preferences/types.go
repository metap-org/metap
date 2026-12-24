package preferences

// Preferences is the caller's own settings (today the locale, the backend half of i18n). The type
// names are the ones the OpenAPI document shows, so they stay as they were when this lived in
// package admin.
type Preferences struct {
	Locale string `json:"locale" required:"false"`
}

// CurrentPreferences is what the caller has now.
type CurrentPreferences struct {
	Locale string `json:"locale"`
	// Chosen is false when Locale is only the default: a UI may then follow the browser.
	Chosen bool `json:"chosen"`
}

type PreferencesResult struct {
	Data *CurrentPreferences `json:"data"`
}
