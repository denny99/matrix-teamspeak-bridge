package connector

import (
	_ "embed"
	"fmt"
	"os"
	"strings"

	up "go.mau.fi/util/configupgrade"
)

//go:embed example-config.yaml
var ExampleConfig string

// Config ist der Block network: in der config.yaml der Bridge.
type Config struct {
	// Address der SSH-Query, host:port (TS3 ab 3.3 und TS6: 10022).
	Address string `yaml:"address"`
	// VoiceHost: Host für den Join-Link im Raum (ts3server://…). Leer = Host aus Address.
	VoiceHost string `yaml:"voice_host"`
	// ServerPort: Sprach-Port des virtuellen Servers (use port=…), Vorgabe 9987.
	ServerPort int `yaml:"server_port"`
	// User und PasswordFile: Query-Login. Das Passwort steht nur in der Datei (Modus 600).
	User         string `yaml:"user"`
	PasswordFile string `yaml:"password_file"`
	// HostKey: SSH-Fingerabdruck "SHA256:…". Leer = beim ersten Verbinden merken (in der DB).
	HostKey string `yaml:"host_key"`
	// MatrixUser bekommt die Verbindung beim Start automatisch (ohne "login").
	MatrixUser string `yaml:"matrix_user"`
	// Nickname der Query-Clients; Kanal-Verbindungen hängen eine Nummer an.
	Nickname string `yaml:"nickname"`
	// Channels: leer = alle Kanäle (ohne Spacer), sonst Namen oder IDs.
	Channels []string `yaml:"channels"`
	// MaxChannels begrenzt die Kanal-Verbindungen (je Kanal eine Query-Verbindung).
	MaxChannels int `yaml:"max_channels"`
	// CommandGapMS: Abstand zwischen zwei Befehlen über alle Verbindungen (Flood-Schutz des Servers).
	CommandGapMS int `yaml:"command_gap_ms"`
	// PrefixName: ausgehende Nachrichten beginnen mit "Name: ".
	PrefixName bool `yaml:"prefix_name"`
}

func upgradeConfig(helper up.Helper) {
	helper.Copy(up.Str, "address")
	helper.Copy(up.Str, "voice_host")
	helper.Copy(up.Int, "server_port")
	helper.Copy(up.Str, "user")
	helper.Copy(up.Str, "password_file")
	helper.Copy(up.Str, "host_key")
	helper.Copy(up.Str, "matrix_user")
	helper.Copy(up.Str, "nickname")
	helper.Copy(up.List, "channels")
	helper.Copy(up.Int, "max_channels")
	helper.Copy(up.Int, "command_gap_ms")
	helper.Copy(up.Bool, "prefix_name")
}

func (tc *TeamSpeakConnector) GetConfig() (string, any, up.Upgrader) {
	return ExampleConfig, &tc.Config, &up.StructUpgrader{
		SimpleUpgrader: up.SimpleUpgrader(upgradeConfig),
		Base:           ExampleConfig,
	}
}

func (c *Config) applyDefaults() {
	if c.ServerPort == 0 {
		c.ServerPort = 9987
	}
	if c.Nickname == "" {
		c.Nickname = "Matrix"
	}
	if c.MaxChannels <= 0 {
		c.MaxChannels = 25
	}
	if c.CommandGapMS <= 0 {
		c.CommandGapMS = 350
	}
	if c.Address != "" && !strings.Contains(c.Address, ":") {
		c.Address += ":10022"
	}
}

// password liest das Query-Passwort aus der Datei.
func (c *Config) password() (string, error) {
	if c.PasswordFile == "" {
		return "", fmt.Errorf("network.password_file ist leer")
	}
	b, err := os.ReadFile(c.PasswordFile)
	if err != nil {
		return "", fmt.Errorf("Query-Passwort lesen: %w", err)
	}
	pw := strings.TrimRight(string(b), "\r\n")
	if pw == "" {
		return "", fmt.Errorf("%s ist leer", c.PasswordFile)
	}
	return pw, nil
}

// ready: alles da, um zu verbinden? Sonst ein Satz, was fehlt.
func (c *Config) ready() error {
	switch {
	case c.Address == "":
		return fmt.Errorf("network.address fehlt")
	case c.User == "":
		return fmt.Errorf("network.user fehlt")
	}
	_, err := c.password()
	return err
}

// wantsChannel: Soll dieser Kanal gespiegelt werden?
func (c *Config) wantsChannel(cid, name string) bool {
	if len(c.Channels) == 0 {
		return !isSpacer(name)
	}
	for _, w := range c.Channels {
		w = strings.TrimSpace(w)
		if w == cid || strings.EqualFold(w, name) {
			return true
		}
	}
	return false
}
