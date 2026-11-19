package models

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"

	"pentagi/cmd/installer/loader"
	"pentagi/cmd/installer/wizard/controller"
	"pentagi/cmd/installer/wizard/locale"
	"pentagi/cmd/installer/wizard/logger"
	"pentagi/cmd/installer/wizard/styles"
	"pentagi/cmd/installer/wizard/window"
	"pentagi/pkg/config"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/vxcontrol/cloud/models"
	"github.com/vxcontrol/cloud/sdk"
)

// schemaNameRegex keeps DATABASE_EXTENSIONS_SCHEMA within PostgreSQL's
// unquoted-identifier rules and 63-byte limit, so a typo surfaces here rather
// than as a failed CREATE EXTENSION on first boot.
var schemaNameRegex = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)

// ServerSettingsFormModel represents the PentAGI server settings configuration form
type ServerSettingsFormModel struct {
	*BaseScreen
}

// NewServerSettingsFormModel creates a new server settings form model
func NewServerSettingsFormModel(c controller.Controller, s styles.Styles, w window.Window) *ServerSettingsFormModel {
	m := &ServerSettingsFormModel{}

	// create base screen with this model as handler (no list handler needed)
	m.BaseScreen = NewBaseScreen(c, s, w, m, nil)

	return m
}

// BuildForm constructs the fields for server settings
func (m *ServerSettingsFormModel) BuildForm() tea.Cmd {
	config := m.GetController().GetServerSettingsConfig()
	fields := []FormField{}

	fields = append(fields, m.createTextField("pentagi_license_key",
		locale.ServerSettingsLicenseKey,
		locale.ServerSettingsLicenseKeyDesc,
		config.LicenseKey,
		true,
	))

	fields = append(fields, m.createTextField("update_strategy",
		locale.ServerSettingsUpdateStrategy,
		locale.ServerSettingsUpdateStrategyDesc,
		config.UpdateStrategy,
		false,
	))

	fields = append(fields, m.createTextField("update_server_host",
		locale.ServerSettingsUpdateServerHost,
		locale.ServerSettingsUpdateServerHostDesc,
		config.UpdateServerHost,
		false,
	))

	fields = append(fields, m.createTextField("support_server_host",
		locale.ServerSettingsSupportServerHost,
		locale.ServerSettingsSupportServerHostDesc,
		config.SupportServerHost,
		false,
	))

	fields = append(fields, m.createTextField("pentagi_tenant_id",
		locale.ServerSettingsTenantID,
		locale.ServerSettingsTenantIDDesc,
		config.TenantID,
		false,
	))

	fields = append(fields, m.createTextField("pentagi_pprof_addr",
		locale.ServerSettingsPprofAddr,
		locale.ServerSettingsPprofAddrDesc,
		config.PprofAddr,
		false,
	))

	// host and port
	fields = append(fields, m.createTextField("pentagi_server_host",
		locale.ServerSettingsHost,
		locale.ServerSettingsHostDesc,
		config.ListenIP,
		false,
	))

	fields = append(fields, m.createTextField("pentagi_server_port",
		locale.ServerSettingsPort,
		locale.ServerSettingsPortDesc,
		config.ListenPort,
		false,
	))

	// public url
	fields = append(fields, m.createTextField("pentagi_public_url",
		locale.ServerSettingsPublicURL,
		locale.ServerSettingsPublicURLDesc,
		config.PublicURL,
		false,
	))

	// cors origins
	fields = append(fields, m.createTextField("pentagi_cors_origins",
		locale.ServerSettingsCORSOrigins,
		locale.ServerSettingsCORSOriginsDesc,
		config.CorsOrigins,
		false,
	))

	// trusted proxies
	fields = append(fields, m.createTextField("pentagi_trusted_proxies",
		locale.ServerSettingsTrustedProxies,
		locale.ServerSettingsTrustedProxiesDesc,
		config.TrustedProxies,
		false,
	))

	// proxy: url, username, password
	fields = append(fields, m.createTextField("proxy_url",
		locale.ServerSettingsProxyURL,
		locale.ServerSettingsProxyURLDesc,
		config.ProxyURL,
		false,
	))
	fields = append(fields, m.createRawField("proxy_username",
		locale.ServerSettingsProxyUsername,
		locale.ServerSettingsProxyUsernameDesc,
		config.ProxyUsername,
		true,
	))
	fields = append(fields, m.createRawField("proxy_password",
		locale.ServerSettingsProxyPassword,
		locale.ServerSettingsProxyPasswordDesc,
		config.ProxyPassword,
		true,
	))

	// http client timeout
	fields = append(fields, m.createTextField("http_client_timeout",
		locale.ServerSettingsHTTPClientTimeout,
		locale.ServerSettingsHTTPClientTimeoutDesc,
		config.HTTPClientTimeout,
		false,
	))
	fields = append(fields, m.createTextField("terminal_tool_timeout",
		locale.ServerSettingsTerminalToolTimeout,
		locale.ServerSettingsTerminalToolTimeoutDesc,
		config.TerminalToolTimeout,
		false,
	))

	// external ssl settings
	fields = append(fields, m.createTextField("external_ssl_ca_path",
		locale.ServerSettingsExternalSSLCAPath,
		locale.ServerSettingsExternalSSLCAPathDesc,
		config.ExternalSSLCAPath,
		false,
	))
	fields = append(fields, m.createTextField("external_ssl_insecure",
		locale.ServerSettingsExternalSSLInsecure,
		locale.ServerSettingsExternalSSLInsecureDesc,
		config.ExternalSSLInsecure,
		false,
	))

	// ssl dir
	fields = append(fields, m.createTextField("pentagi_ssl_dir",
		locale.ServerSettingsSSLDir,
		locale.ServerSettingsSSLDirDesc,
		config.SSLDir,
		false,
	))

	// data dir
	fields = append(fields, m.createTextField("pentagi_data_dir",
		locale.ServerSettingsDataDir,
		locale.ServerSettingsDataDirDesc,
		config.DataDir,
		false,
	))

	// cookie signing salt (masked)
	fields = append(fields, m.createTextField("pentagi_cookie_signing_salt",
		locale.ServerSettingsCookieSigningSalt,
		locale.ServerSettingsCookieSigningSaltDesc,
		config.CookieSigningSalt,
		true,
	))

	fields = append(fields, m.createTextField("database_extensions_schema",
		locale.ServerSettingsDatabaseExtensionsSchema,
		locale.ServerSettingsDatabaseExtensionsSchemaDesc,
		config.DatabaseExtensionsSchema,
		false,
	))

	fields = append(fields, m.createTextField("database_search_path_via_options",
		locale.ServerSettingsDatabaseSearchPathViaOptions,
		locale.ServerSettingsDatabaseSearchPathViaOptionsDesc,
		config.DatabaseSearchPathViaOpt,
		false,
	))

	m.SetFormFields(fields)
	return nil
}

func (m *ServerSettingsFormModel) createTextField(key, title, description string, envVar loader.EnvVar, masked bool) FormField {
	// reuse generic text input builder
	input := NewTextInput(m.GetStyles(), m.GetWindow(), envVar)

	return FormField{
		Key:         key,
		Title:       title,
		Description: description,
		Required:    false,
		Masked:      masked,
		Input:       input,
		Value:       input.Value(),
	}
}

// createRawField is used for non-env raw values (like usernames/passwords parsed from URLs)
func (m *ServerSettingsFormModel) createRawField(key, title, description, value string, masked bool) FormField {
	input := NewTextInput(m.GetStyles(), m.GetWindow(), loader.EnvVar{Value: value})
	return FormField{
		Key:         key,
		Title:       title,
		Description: description,
		Required:    false,
		Masked:      masked,
		Input:       input,
		Value:       input.Value(),
	}
}

func (m *ServerSettingsFormModel) GetFormTitle() string {
	return locale.ServerSettingsFormTitle
}

func (m *ServerSettingsFormModel) GetFormDescription() string {
	return locale.ServerSettingsFormDescription
}

func (m *ServerSettingsFormModel) GetFormName() string {
	return locale.ServerSettingsFormName
}

func (m *ServerSettingsFormModel) GetFormSummary() string {
	return ""
}

func (m *ServerSettingsFormModel) GetFormOverview() string {
	var sections []string

	sections = append(sections, m.GetStyles().Subtitle.Render(locale.ServerSettingsFormTitle))
	sections = append(sections, "")
	sections = append(sections, m.GetStyles().Paragraph.Bold(true).Render(locale.ServerSettingsFormDescription))
	sections = append(sections, "")
	sections = append(sections, m.GetStyles().Paragraph.Render(locale.ServerSettingsFormOverview))

	return strings.Join(sections, "\n")
}

func (m *ServerSettingsFormModel) GetCurrentConfiguration() string {
	var sections []string
	cfg := m.GetController().GetServerSettingsConfig()

	sections = append(sections, m.GetStyles().Subtitle.Render(m.GetFormName()))

	getMaskedValue := func(value string) string {
		maskedValue := strings.Repeat("*", len(value))
		if len(value) > 15 {
			maskedValue = maskedValue[:15] + "..."
		}
		return maskedValue
	}

	licenseStatus := m.GetStyles().Muted.Render(locale.StatusNotConfigured)
	if licenseKey := loader.Unquote(cfg.LicenseKey.Value); licenseKey != "" {
		licenseStatus = m.GetStyles().Muted.Render(locale.StatusConfigured)
		if _, err := sdk.IntrospectLicenseKey(licenseKey); err != nil {
			licenseStatus = m.GetStyles().Warning.Render(locale.ServerSettingsLicenseKeyUnreadable)
		}
	}
	sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsLicenseKeyHint, licenseStatus))

	if tenantID := cfg.TenantID.Value; tenantID != "" {
		tenantID = m.GetStyles().Info.Render(tenantID)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsTenantIDHint, tenantID))
	} else {
		tenantID = locale.StatusNotConfigured
		tenantID = m.GetStyles().Muted.Render(tenantID)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsTenantIDHint, tenantID))
	}

	// both only take effect with a tenant configured, so keep them out of the
	// overview of a single-instance deployment
	if cfg.TenantID.Value != "" {
		if schema := cfg.DatabaseExtensionsSchema.Value; schema != "" {
			schema = m.GetStyles().Info.Render(schema)
			sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsDatabaseExtensionsSchemaHint, schema))
		} else if schema := cfg.DatabaseExtensionsSchema.Default; schema != "" {
			schema = m.GetStyles().Muted.Render(schema)
			sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsDatabaseExtensionsSchemaHint, schema))
		}

		if viaOptions := cfg.DatabaseSearchPathViaOpt.Value; viaOptions == "true" {
			viaOptions = m.GetStyles().Info.Render("Enabled")
			sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsDatabaseSearchPathViaOptionsHint, viaOptions))
		} else {
			viaOptions = m.GetStyles().Muted.Render("Disabled")
			sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsDatabaseSearchPathViaOptionsHint, viaOptions))
		}
	}

	if pprofAddr := cfg.PprofAddr.Value; pprofAddr != "" {
		pprofAddr = m.GetStyles().Info.Render(pprofAddr)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsPprofAddrHint, pprofAddr))
	} else {
		pprofAddr = locale.StatusNotConfigured
		pprofAddr = m.GetStyles().Muted.Render(pprofAddr)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsPprofAddrHint, pprofAddr))
	}

	if listenIP := cfg.ListenIP.Value; listenIP != "" {
		listenIP = m.GetStyles().Info.Render(listenIP)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsHostHint, listenIP))
	} else if listenIP := cfg.ListenIP.Default; listenIP != "" {
		listenIP = m.GetStyles().Muted.Render(listenIP)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsHostHint, listenIP))
	}

	if listenPort := cfg.ListenPort.Value; listenPort != "" {
		listenPort = m.GetStyles().Info.Render(listenPort)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsPortHint, listenPort))
	} else if listenPort := cfg.ListenPort.Default; listenPort != "" {
		listenPort = m.GetStyles().Muted.Render(listenPort)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsPortHint, listenPort))
	}

	if publicURL := cfg.PublicURL.Value; publicURL != "" {
		publicURL = m.GetStyles().Info.Render(publicURL)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsPublicURLHint, publicURL))
	} else if publicURL := cfg.PublicURL.Default; publicURL != "" {
		publicURL = m.GetStyles().Muted.Render(publicURL)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsPublicURLHint, publicURL))
	}

	if cors := cfg.CorsOrigins.Value; cors != "" {
		cors = m.GetStyles().Info.Render(cors)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsCORSOriginsHint, cors))
	} else if cors := cfg.CorsOrigins.Default; cors != "" {
		cors = m.GetStyles().Muted.Render(cors)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsCORSOriginsHint, cors))
	}

	if proxyURL := cfg.ProxyURL.Value; proxyURL != "" {
		proxyURL = m.GetStyles().Info.Render(proxyURL)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsProxyURLHint, proxyURL))
	} else {
		proxyURL = locale.StatusNotConfigured
		proxyURL = m.GetStyles().Muted.Render(proxyURL)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsProxyURLHint, proxyURL))
	}

	if proxyUsername := getMaskedValue(cfg.ProxyUsername); proxyUsername != "" {
		proxyUsername = m.GetStyles().Muted.Render(proxyUsername)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsProxyUsernameHint, proxyUsername))
	}

	if proxyPassword := getMaskedValue(cfg.ProxyPassword); proxyPassword != "" {
		proxyPassword = m.GetStyles().Muted.Render(proxyPassword)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsProxyPasswordHint, proxyPassword))
	}

	if httpTimeout := cfg.HTTPClientTimeout.Value; httpTimeout != "" {
		httpTimeout = m.GetStyles().Info.Render(httpTimeout + "s")
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsHTTPClientTimeoutHint, httpTimeout))
	} else if httpTimeout := cfg.HTTPClientTimeout.Default; httpTimeout != "" {
		httpTimeout = m.GetStyles().Muted.Render(httpTimeout + "s")
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsHTTPClientTimeoutHint, httpTimeout))
	}

	if terminalTimeout := cfg.TerminalToolTimeout.Value; terminalTimeout != "" {
		terminalTimeout = m.GetStyles().Info.Render(terminalTimeout + "s")
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsTerminalToolTimeoutHint, terminalTimeout))
	} else if terminalTimeout := cfg.TerminalToolTimeout.Default; terminalTimeout != "" {
		terminalTimeout = m.GetStyles().Muted.Render(terminalTimeout + "s")
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsTerminalToolTimeoutHint, terminalTimeout))
	}

	if externalSSLCAPath := cfg.ExternalSSLCAPath.Value; externalSSLCAPath != "" {
		externalSSLCAPath = m.GetStyles().Info.Render(externalSSLCAPath)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsExternalSSLCAPathHint, externalSSLCAPath))
	} else {
		externalSSLCAPath = locale.StatusNotConfigured
		externalSSLCAPath = m.GetStyles().Muted.Render(externalSSLCAPath)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsExternalSSLCAPathHint, externalSSLCAPath))
	}

	if externalSSLInsecure := cfg.ExternalSSLInsecure.Value; externalSSLInsecure == "true" {
		externalSSLInsecure = m.GetStyles().Warning.Render("Enabled (⚠ Insecure)")
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsExternalSSLInsecureHint, externalSSLInsecure))
	} else if externalSSLInsecure := cfg.ExternalSSLInsecure.Default; externalSSLInsecure == "false" || externalSSLInsecure == "" {
		externalSSLInsecure = m.GetStyles().Muted.Render("Disabled")
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsExternalSSLInsecureHint, externalSSLInsecure))
	}

	if sslDir := cfg.SSLDir.Value; sslDir != "" {
		sslDir = m.GetStyles().Info.Render(sslDir)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsSSLDirHint, sslDir))
	} else if sslDir := cfg.SSLDir.Default; sslDir != "" {
		sslDir = m.GetStyles().Muted.Render(sslDir)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsSSLDirHint, sslDir))
	}

	if dataDir := cfg.DataDir.Value; dataDir != "" {
		dataDir = m.GetStyles().Info.Render(dataDir)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsDataDirHint, dataDir))
	} else if dataDir := cfg.DataDir.Default; dataDir != "" {
		dataDir = m.GetStyles().Muted.Render(dataDir)
		sections = append(sections, fmt.Sprintf("• %s: %s", locale.ServerSettingsDataDirHint, dataDir))
	}

	return strings.Join(sections, "\n")
}

func (m *ServerSettingsFormModel) IsConfigured() bool {
	cfg := m.GetController().GetServerSettingsConfig()
	return cfg.ListenIP.Value != "" && cfg.ListenPort.Value != ""
}

func (m *ServerSettingsFormModel) GetHelpContent() string {
	var sections []string

	sections = append(sections, m.GetStyles().Subtitle.Render(locale.ServerSettingsFormTitle))
	sections = append(sections, "")
	sections = append(sections, m.GetStyles().Paragraph.Bold(true).Render(locale.ServerSettingsFormDescription))
	sections = append(sections, "")
	sections = append(sections, m.GetStyles().Paragraph.Render(locale.ServerSettingsGeneralHelp))
	sections = append(sections, "")

	fieldIndex := m.GetFocusedIndex()
	fields := m.GetFormFields()

	if fieldIndex >= 0 && fieldIndex < len(fields) {
		field := fields[fieldIndex]
		switch field.Key {
		case "pentagi_license_key":
			sections = append(sections, locale.ServerSettingsLicenseKeyHelp)
		case "pentagi_tenant_id":
			sections = append(sections, locale.ServerSettingsTenantIDHelp)
		case "pentagi_pprof_addr":
			sections = append(sections, locale.ServerSettingsPprofAddrHelp)
		case "pentagi_server_host":
			sections = append(sections, locale.ServerSettingsHostHelp)
		case "pentagi_server_port":
			sections = append(sections, locale.ServerSettingsPortHelp)
		case "pentagi_public_url":
			sections = append(sections, locale.ServerSettingsPublicURLHelp)
		case "pentagi_cors_origins":
			sections = append(sections, locale.ServerSettingsCORSOriginsHelp)
		case "pentagi_trusted_proxies":
			sections = append(sections, locale.ServerSettingsTrustedProxiesHelp)
		case "proxy_url":
			sections = append(sections, locale.ServerSettingsProxyURLHelp)
		case "http_client_timeout":
			sections = append(sections, locale.ServerSettingsHTTPClientTimeoutHelp)
		case "terminal_tool_timeout":
			sections = append(sections, locale.ServerSettingsTerminalToolTimeoutHelp)
		case "external_ssl_ca_path":
			sections = append(sections, locale.ServerSettingsExternalSSLCAPathHelp)
		case "external_ssl_insecure":
			sections = append(sections, locale.ServerSettingsExternalSSLInsecureHelp)
		case "pentagi_ssl_dir":
			sections = append(sections, locale.ServerSettingsSSLDirHelp)
		case "pentagi_data_dir":
			sections = append(sections, locale.ServerSettingsDataDirHelp)
		case "pentagi_cookie_signing_salt":
			sections = append(sections, locale.ServerSettingsCookieSigningSaltHelp)
		case "database_extensions_schema":
			sections = append(sections, locale.ServerSettingsDatabaseExtensionsSchemaHelp)
		case "database_search_path_via_options":
			sections = append(sections, locale.ServerSettingsDatabaseSearchPathViaOptionsHelp)
		default:
			sections = append(sections, locale.ServerSettingsFormOverview)
		}
	}

	return strings.Join(sections, "\n")
}

func (m *ServerSettingsFormModel) HandleSave() error {
	cfg := m.GetController().GetServerSettingsConfig()
	fields := m.GetFormFields()

	newCfg := &controller.ServerSettingsConfig{
		TenantID:                 cfg.TenantID,
		LicenseKey:               cfg.LicenseKey,
		UpdateStrategy:           cfg.UpdateStrategy,
		UpdateServerHost:         cfg.UpdateServerHost,
		SupportServerHost:        cfg.SupportServerHost,
		PprofAddr:                cfg.PprofAddr,
		ListenIP:                 cfg.ListenIP,
		ListenPort:               cfg.ListenPort,
		CorsOrigins:              cfg.CorsOrigins,
		TrustedProxies:           cfg.TrustedProxies,
		CookieSigningSalt:        cfg.CookieSigningSalt,
		ProxyURL:                 cfg.ProxyURL,
		HTTPClientTimeout:        cfg.HTTPClientTimeout,
		TerminalToolTimeout:      cfg.TerminalToolTimeout,
		ExternalSSLCAPath:        cfg.ExternalSSLCAPath,
		ExternalSSLInsecure:      cfg.ExternalSSLInsecure,
		SSLDir:                   cfg.SSLDir,
		DataDir:                  cfg.DataDir,
		PublicURL:                cfg.PublicURL,
		DatabaseExtensionsSchema: cfg.DatabaseExtensionsSchema,
		DatabaseSearchPathViaOpt: cfg.DatabaseSearchPathViaOpt,
	}

	for _, field := range fields {
		value := strings.TrimSpace(field.Input.Value())

		switch field.Key {
		case "pentagi_license_key":
			value = loader.Unquote(value)
			if value != "" {
				if info, err := sdk.IntrospectLicenseKey(value); err != nil {
					return fmt.Errorf("invalid license key: %v", err)
				} else if !info.IsValid() {
					return fmt.Errorf("invalid license key")
				}
			}
			newCfg.LicenseKey.Value = value
		case "update_strategy":
			// Empty means "use the default", which is a legitimate answer and the
			// one every existing installation currently gives. Anything else has to
			// be a member of the vocabulary: the field is free text, so this is the
			// only thing standing between a typo and an installation that quietly
			// falls back to a channel the user did not pick.
			if value != "" {
				if err := models.UpdateStrategy(strings.ToLower(value)).Valid(); err != nil {
					return fmt.Errorf("invalid update strategy %q: use preview, stable or nightly", value)
				}
				value = strings.ToLower(value)
			}
			newCfg.UpdateStrategy.Value = value
		case "update_server_host":
			newCfg.UpdateServerHost.Value = value
		case "support_server_host":
			newCfg.SupportServerHost.Value = value
		case "pentagi_tenant_id":
			if err := (&config.Config{TenantID: value}).ValidateTenantID(); err != nil {
				return err
			}
			newCfg.TenantID.Value = value
		case "pentagi_pprof_addr":
			if value != "" {
				if _, _, err := net.SplitHostPort(value); err != nil {
					return fmt.Errorf("invalid pprof address: must be host:port (e.g., :7777 or 127.0.0.1:7778)")
				}
			}
			newCfg.PprofAddr.Value = value
		case "pentagi_server_host":
			newCfg.ListenIP.Value = value
		case "pentagi_server_port":
			if value != "" {
				if _, err := strconv.Atoi(value); err != nil {
					return fmt.Errorf("invalid port: %s", value)
				}
			}
			newCfg.ListenPort.Value = value
		case "pentagi_public_url":
			newCfg.PublicURL.Value = value
		case "pentagi_cors_origins":
			newCfg.CorsOrigins.Value = value
		case "pentagi_trusted_proxies":
			newCfg.TrustedProxies.Value = value
		case "proxy_url":
			newCfg.ProxyURL.Value = value
		case "proxy_username":
			newCfg.ProxyUsername = value
		case "proxy_password":
			newCfg.ProxyPassword = value
		case "http_client_timeout":
			if value != "" {
				if timeout, err := strconv.Atoi(value); err != nil {
					return fmt.Errorf("invalid HTTP client timeout: must be a number")
				} else if timeout < 0 {
					return fmt.Errorf("invalid HTTP client timeout: must be >= 0")
				}
			}
			newCfg.HTTPClientTimeout.Value = value
		case "terminal_tool_timeout":
			if value != "" {
				if timeout, err := strconv.Atoi(value); err != nil {
					return fmt.Errorf("invalid terminal tool timeout: must be a number")
				} else if timeout < 0 {
					return fmt.Errorf("invalid terminal tool timeout: must be >= 0")
				}
			}
			newCfg.TerminalToolTimeout.Value = value
		case "external_ssl_ca_path":
			newCfg.ExternalSSLCAPath.Value = value
		case "external_ssl_insecure":
			if value != "" && value != "true" && value != "false" {
				return fmt.Errorf("invalid value for skip SSL verification: must be 'true' or 'false'")
			}
			newCfg.ExternalSSLInsecure.Value = value
		case "pentagi_ssl_dir":
			newCfg.SSLDir.Value = value
		case "pentagi_data_dir":
			newCfg.DataDir.Value = value
		case "pentagi_cookie_signing_salt":
			newCfg.CookieSigningSalt.Value = value
		case "database_extensions_schema":
			if value != "" && !schemaNameRegex.MatchString(value) {
				return fmt.Errorf("invalid extensions schema: must match %s", schemaNameRegex.String())
			}
			newCfg.DatabaseExtensionsSchema.Value = value
		case "database_search_path_via_options":
			if value != "" && value != "true" && value != "false" {
				return fmt.Errorf("invalid value for search path via options: must be 'true' or 'false'")
			}
			newCfg.DatabaseSearchPathViaOpt.Value = value
		}
	}

	if err := m.GetController().UpdateServerSettingsConfig(newCfg); err != nil {
		logger.Errorf("[ServerSettingsFormModel] SAVE: error updating server settings: %v", err)
		return err
	}

	logger.Log("[ServerSettingsFormModel] SAVE: success")
	return nil
}

func (m *ServerSettingsFormModel) HandleReset() {
	m.GetController().ResetServerSettingsConfig()
	m.BuildForm()
}

func (m *ServerSettingsFormModel) OnFieldChanged(fieldIndex int, oldValue, newValue string) {
	// no-op for now
}

func (m *ServerSettingsFormModel) GetFormFields() []FormField {
	return m.fields
}

func (m *ServerSettingsFormModel) SetFormFields(fields []FormField) {
	m.fields = fields
}

// Update handles screen-specific input, then delegates to base screen
func (m *ServerSettingsFormModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if cmd := m.HandleFieldInput(msg); cmd != nil {
			return m, cmd
		}
	}

	cmd := m.BaseScreen.Update(msg)
	return m, cmd
}

// compile-time interface validation
var _ BaseScreenModel = (*ServerSettingsFormModel)(nil)
var _ BaseScreenHandler = (*ServerSettingsFormModel)(nil)
