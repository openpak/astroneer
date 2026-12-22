package main

import (
	"flag"
	"log"
	"os"
	"strings"
)

// loadFlags registers every knob (flag first, environment as the default) and
// returns a Config once the flags are parsed. Called once from main.
func loadFlags() *Config {
	cfg := &Config{}
	flag.StringVar(&cfg.Addr, "addr", envOr("ASTRONEER_HTTP_ADDR", ":23560"),
		"plain HTTP listen address, behind the TLS terminator (env ASTRONEER_HTTP_ADDR)")
	flag.StringVar(&cfg.HealthAddr, "health-addr", envOr("ASTRONEER_HEALTH_ADDR", ":23561"),
		"health listen address (env ASTRONEER_HEALTH_ADDR)")
	flag.StringVar(&cfg.NexBase, "nex-base", envOr("ASTRONEER_NEX_BASE", "23180"),
		"switch-nex NEX port base for this title (env ASTRONEER_NEX_BASE)")
	flag.StringVar(&cfg.NexHost, "nex-host", envOr("ASTRONEER_NEX_HOST", "127.0.0.1"),
		"switch-nex host the console dials (env ASTRONEER_NEX_HOST)")
	flag.StringVar(&cfg.PlayFabURL, "playfab-url", envOr("ASTRONEER_PLAYFAB_URL", ""),
		"playfab shim base URL, empty serves PlayFab locally (env ASTRONEER_PLAYFAB_URL)")
	flag.StringVar(&cfg.TitleID, "title-id", envOr("ASTRONEER_TITLE_ID", "0100E63013E60000"),
		"Switch title ID this service answers for (env ASTRONEER_TITLE_ID)")
	flag.StringVar(&cfg.NXInternalURL, "nx-internal-url", envOr("NX_INTERNAL_URL", ""),
		"nx-baas internal API URL for Nintendo identity verification (env NX_INTERNAL_URL)")
	flag.StringVar(&cfg.NXInternalKey, "nx-internal-key", envOr("NX_INTERNAL_KEY", os.Getenv("OPENPAK_INTERNAL_KEY")),
		"shared secret for nx-baas internal identity lookup (env NX_INTERNAL_KEY)")
	flag.StringVar(&cfg.RewardsURL, "rewards-url", envOr("REWARDS_EVENTS_URL", ""),
		"OpenPak Rewards base URL for QBITS wallet and EXO Outfitters shop (env REWARDS_EVENTS_URL)")
	flag.StringVar(&cfg.RewardsKey, "rewards-key", readSecretEnv("REWARDS_EVENTS_KEY", "REWARDS_EVENTS_KEY_FILE"),
		"shared secret for OpenPak Rewards adapter routes (env REWARDS_EVENTS_KEY / _FILE)")
	flag.StringVar(&cfg.RewardsGame, "rewards-game", envOr("ASTRONEER_REWARDS_GAME", "astroneer"),
		"OpenPak Rewards game slug for ASTRONEER cosmetics (env ASTRONEER_REWARDS_GAME)")
	flag.StringVar(&cfg.AchievementsAddr, "achievements-addr", envOr("ASTRONEER_ACHIEVEMENTS_ADDR", ""),
		"optional OpenPak achievements core gRPC address (env ASTRONEER_ACHIEVEMENTS_ADDR)")
	flag.StringVar(&cfg.AchievementsKey, "achievements-key", readSecretEnv("ASTRONEER_ACHIEVEMENTS_KEY", "ASTRONEER_ACHIEVEMENTS_KEY_FILE"),
		"shared secret for OpenPak achievements core (env ASTRONEER_ACHIEVEMENTS_KEY / _FILE, fallback ACHIEVEMENTS_INTERNAL_KEY)")
	flag.StringVar(&cfg.StateDir, "state-dir", envOr("ASTRONEER_STATE_DIR", ""),
		"optional state directory for persisted PlayFab UserData (env ASTRONEER_STATE_DIR)")
	flag.Parse()
	if cfg.AchievementsKey == "" {
		cfg.AchievementsKey = readSecretEnv("ACHIEVEMENTS_INTERNAL_KEY", "ACHIEVEMENTS_INTERNAL_KEY_FILE")
	}
	cfg.PlayFabURL = strings.TrimRight(cfg.PlayFabURL, "/")
	cfg.NXInternalURL = strings.TrimRight(cfg.NXInternalURL, "/")
	cfg.RewardsURL = strings.TrimRight(cfg.RewardsURL, "/")
	return cfg
}

func envOr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func readSecretEnv(valKey, fileKey string) string {
	if v := strings.TrimSpace(os.Getenv(valKey)); v != "" {
		return v
	}
	path := strings.TrimSpace(os.Getenv(fileKey))
	if path == "" {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		log.Printf("[astroneer] unable to read %s: %v", fileKey, err)
		return ""
	}
	return strings.TrimSpace(string(raw))
}
