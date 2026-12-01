package config

import (
	"errors"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"foldex/internal/pkg/privatenet"
	"foldex/internal/pkg/resourcebudget"
)

// MailConfig holds transactional-mail wiring (internal/mailer).
//
// Driver defaults to "log", which writes the message body — invite link
// included — to the structured log instead of sending it. That is the right
// default for a self-hosted product: an operator who never configures SMTP
// must still be able to complete an invite flow.
type MailConfig struct {
	Driver             string
	Host               string
	Port               int
	Username           string
	Password           string
	From               string
	FromName           string
	STARTTLS           bool
	TLS                bool
	InsecureSkipVerify bool

	// Transport decides who SENDS. "inproc" (default) renders and sends inside
	// the backend; "amqp" forwards the still-sealed message to a broker for
	// cmd/mailer to pick up. An unknown value refuses to boot rather than
	// falling back, because a silent downgrade is invisible until an operator
	// scales the workers and wonders where half the mail went.
	Transport      string
	AMQPURL        string
	AMQPExchange   string
	AMQPQueue      string
	AMQPRoutingKey string

	// AllowPlaintextAMQP lets amqp:// reach a broker that is NOT loopback. Off by
	// default: the URL carries the broker credential in clear, and the routing
	// metadata with it. It is honoured only for an address that is verifiably
	// private -- an operator saying "internal network" cannot make a public
	// address one, and a typo in an octet should not put the password on the
	// internet.
	AllowPlaintextAMQP bool
	AMQPPrefetch       int

	// OutboxBatch and OutboxPollSec tune the relay's drain loop. Both are
	// clamped rather than validated: they are throughput knobs, and an operator
	// who typos one should get the default, not a backend that will not start.
	OutboxBatch   int
	OutboxPollSec int
}

// MailTransport values.
const (
	MailTransportInproc = "inproc"
	MailTransportAMQP   = "amqp"
)

// UsesBroker reports whether the relay should publish to AMQP.
func (m MailConfig) UsesBroker() bool { return m.Transport == MailTransportAMQP }

// ObjectStoreConfig holds S3-compatible object-storage parameters (RustFS).
type ObjectStoreConfig struct {
	Endpoint                    string
	AccessKey                   string
	SecretKey                   string
	Bucket                      string
	UseSSL                      bool
	AllowInsecureDevCredentials bool
}

type Config struct {
	Port               string
	BindAddr           string // listen address; default 127.0.0.1 (single-user threat model)
	DBURL              string
	PreviewConcurrency int
	PreviewTimeoutSec  int
	CORSOrigins        []string

	// ImageDecodeBudgetMB is the process-wide memory ceiling for image
	// decodes in flight (internal/imageopt budget). Unset or ≤ 0 means the
	// 256 MiB default; imageopt.SetBudget floors it at 64 MiB.
	ImageDecodeBudgetMB int

	// MetricsToken protects GET /metrics (Prometheus scrape). Empty disables
	// the endpoint (503) — metrics expose route shapes, traffic volume and
	// pool sizing, which is reconnaissance material on a multi-tenant
	// instance, so there is no unauthenticated mode. The scraper sends the
	// same value as `Authorization: Bearer <token>`.
	MetricsToken string

	// BackupAgentURL and BackupAgentToken open the artifact download bridge
	// (ADR-48). BOTH are required; either alone leaves the bridge closed,
	// which is the default and keeps INV-171's wall exactly where it was — the
	// web process still holds no bucket credential and still cannot read a
	// backup on its own. Half-configured is treated as OFF rather than as a
	// boot error: the safe state is the one that changes nothing.
	BackupAgentURL   string
	BackupAgentToken string

	// OTelEndpoint is the OTLP gRPC endpoint distributed traces are exported
	// to (standard OTEL_EXPORTER_OTLP_ENDPOINT: "host:4317" or with an
	// http/https scheme). Empty keeps tracing fully disabled — no provider,
	// no exporter, no per-request spans. See internal/tracing.
	OTelEndpoint string

	// AuthEnabled turns on the multi-user authentication stack (ADR-30).
	//
	// Defaults to TRUE since PR4. On an upgraded install the first visit lands
	// on the setup screen, which CLAIMS the placeholder admin migration 000017
	// created — the row every pre-existing link, note, folder and tag was
	// adopted into — so the operator's library is intact behind their new
	// account rather than stranded under an unreachable pending row.
	//
	// Setting it to 0 keeps the old behaviour: the router injects the bootstrap
	// admin as the principal for every request and nothing ever asks for a
	// password. That is a real escape hatch for a machine on a private network
	// with one user, not a deprecated flag.
	AuthEnabled bool

	// AuthPublicURL is the origin baked into invite links.
	//
	// It cannot be derived from the request: Host and X-Forwarded-Host are
	// attacker-supplied, and building a credential-bearing link from them is
	// the classic reset-poisoning primitive — the mail reaches the real user
	// but points at the attacker's host.
	//
	// The default is http://localhost:9088 and that is NOT a stale copy of the
	// compose stack's origin — it is the Vite dev server (web/vite.config.ts
	// listens on 9088 and proxies /api, /go and /n), which is the only setup
	// that runs this binary with no environment at all. The compose stack sets
	// the variable explicitly, to https://localhost:${WEB_HTTPS_PORT}. Do not
	// "align" this with the compose value: that would point the dev workflow's
	// invite links at a port the dev workflow does not serve.
	AuthPublicURL string
	// AuthCookieSecure marks session cookies HTTPS-only. It defaults to the
	// inverse of a loopback bind: a local dev server on plain HTTP must not set
	// Secure (the browser silently drops the cookie and login appears to
	// succeed then immediately forget), while anything network-reachable must.
	AuthCookieSecure bool
	AuthCookieDomain string

	AuthAccessTTLMin     int
	AuthRefreshTTLDays   int
	AuthAbsoluteTTLDays  int
	AuthRefreshGraceSec  int
	AuthSweepIntervalMin int
	AuthSweepRetainDays  int

	// AuthEncryptionKey (base64) encrypts TOTP seeds at rest. Unlike the
	// folder-unlock key, this one CANNOT be regenerated: losing it makes every
	// stored seed undecryptable and locks every 2FA user out permanently. That
	// is why the path variable is mandatory when auto-generating — see
	// internal/pkg/keyfile's AllowEphemeral.
	AuthEncryptionKey     string
	AuthEncryptionKeyPath string
	AuthEncryptionAutoGen bool

	// AuthTOTPIssuer is the label authenticator apps display. It defaults to
	// the public URL's host so a user with two foldex instances can tell the
	// two entries apart.
	AuthTOTPIssuer string

	// TrustedProxyIPs (CSV of IPs or CIDRs) is the set of peers whose
	// X-Forwarded-For header may be believed. Empty means "believe nobody",
	// which is the right default for the loopback bind that ships: a spoofable
	// client address is worse than a coarse one, because it lets an attacker
	// both evade their own rate-limit bucket and pin the cost on someone else.
	TrustedProxyIPs string

	// AuthRequire2FAForAdmins forces administrators through TOTP enrollment
	// before they can use the app. An admin can invite, promote and delete
	// accounts, so a stolen admin password should not be one factor away from
	// the whole instance.
	AuthRequire2FAForAdmins bool

	// Google OAuth (ADR-31). All three are required together; with any of them
	// empty the provider reports itself disabled and the routes answer
	// "not configured" instead of failing halfway through a redirect.
	//
	// The redirect URI is DERIVED from AuthPublicURL rather than configured
	// separately, so it cannot drift from the origin the invite and reset links
	// already use — and so an operator cannot point it at a host they do not
	// control.
	GoogleClientID     string
	GoogleClientSecret string

	// PublicNumericIDs re-enables the legacy /go/{42} and /n/{42} forms (ADR-32).
	// Off by default: both routes resolve without a session, so with content
	// now shared across accounts a dense BIGSERIAL in the path lets anyone
	// enumerate — and click-log — every link and note on the instance. The
	// escape hatch exists for instances with old /go/42 links already shared.
	PublicNumericIDs bool

	Mail        MailConfig
	ObjectStore ObjectStoreConfig

	// Change-check worker (internal/changecheck). Per-link opt-in, runs
	// hourly/daily/weekly diffs and fires Web Push notifications.
	ChangeCheckEnabled         bool
	ChangeCheckConcurrency     int
	ChangeCheckScanIntervalSec int
	ChangeCheckFetchTimeoutSec int

	// Web Push / VAPID (internal/push). When all three VAPID values are
	// empty and VAPID_AUTO_GENERATE=1 (default), the push package generates
	// and persists a keypair under /data/vapid.json on first boot.
	VAPIDPublicKey    string
	VAPIDPrivateKey   string
	VAPIDSubject      string
	VAPIDAutoGenerate bool
	VAPIDStatePath    string

	// Folder-unlock-token HMAC secret (internal/folders). Same env→file→
	// autogen shape as VAPID above — see folders.LoadOrGenerateFolderUnlockKey.
	FolderUnlockKey          string
	FolderUnlockKeyPath      string
	FolderUnlockAutoGenerate bool
}

// defaultImageDecodeBudgetMB mirrors imageopt.DefaultBudgetBytes (in MiB);
// config does not import imageopt so it stays free of the image decoders.
const defaultImageDecodeBudgetMB = 256

func Load() (Config, error) {
	cfg := Config{
		Port:               envOr("BACKEND_PORT", "9089"),
		BindAddr:           envOr("BACKEND_BIND", "127.0.0.1"),
		DBURL:              os.Getenv("DB_URL"),
		PreviewConcurrency: envInt("PREVIEW_WORKER_CONCURRENCY", 4),
		PreviewTimeoutSec:  envInt("PREVIEW_FETCH_TIMEOUT_SEC", 5),
		CORSOrigins:        splitCSV(envOr("CORS_ORIGINS", "*")),
		MetricsToken:       os.Getenv("METRICS_TOKEN"),
		BackupAgentURL:     strings.TrimSpace(os.Getenv("BACKUP_AGENT_URL")),
		BackupAgentToken:   strings.TrimSpace(os.Getenv("BACKUP_AGENT_TOKEN")),
		OTelEndpoint:       os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"),
		AuthEnabled:        envBool("AUTH_ENABLED", true),
		AuthPublicURL:      envOr("AUTH_PUBLIC_URL", "http://localhost:9088"),
		AuthCookieDomain:   os.Getenv("AUTH_COOKIE_DOMAIN"),
		// Clamped in Load(): see normalizeAuth.
		AuthAccessTTLMin:     envInt("AUTH_ACCESS_TTL_MIN", 15),
		AuthRefreshTTLDays:   envInt("AUTH_REFRESH_TTL_DAYS", 30),
		AuthAbsoluteTTLDays:  envInt("AUTH_ABSOLUTE_TTL_DAYS", 90),
		AuthRefreshGraceSec:  envInt("AUTH_REFRESH_GRACE_SEC", 10),
		AuthSweepIntervalMin: envInt("AUTH_SWEEP_INTERVAL_MIN", 60),
		AuthSweepRetainDays:  envInt("AUTH_SWEEP_RETAIN_DAYS", 7),

		AuthEncryptionKey:     os.Getenv("AUTH_ENCRYPTION_KEY"),
		AuthEncryptionKeyPath: envOr("AUTH_ENCRYPTION_KEY_PATH", "/data/auth_encryption.key"),
		AuthEncryptionAutoGen: envBool("AUTH_ENCRYPTION_AUTO_GENERATE", true),
		AuthTOTPIssuer:        os.Getenv("AUTH_TOTP_ISSUER"),

		TrustedProxyIPs:         os.Getenv("TRUSTED_PROXY_IPS"),
		AuthRequire2FAForAdmins: envBool("AUTH_REQUIRE_2FA_FOR_ADMINS", true),
		GoogleClientID:          os.Getenv("GOOGLE_CLIENT_ID"),
		GoogleClientSecret:      os.Getenv("GOOGLE_CLIENT_SECRET"),
		PublicNumericIDs:        envBool("PUBLIC_NUMERIC_IDS", false),
		Mail:                    mailFromEnv(),
		ObjectStore: ObjectStoreConfig{
			// RUSTFS_* is canonical. MINIO_* is accepted as a one-release
			// migration fallback so existing .env files keep working.
			Endpoint:                    envFirst("RUSTFS_ENDPOINT", "MINIO_ENDPOINT", "localhost:9000"),
			AccessKey:                   envFirst("RUSTFS_ACCESS_KEY", "MINIO_ACCESS_KEY", "foldex"),
			SecretKey:                   envFirst("RUSTFS_SECRET_KEY", "MINIO_SECRET_KEY", ""),
			Bucket:                      envFirst("RUSTFS_BUCKET", "MINIO_BUCKET", "foldex-screenshots"),
			UseSSL:                      envBoolFirst("RUSTFS_USE_SSL", "MINIO_USE_SSL", false),
			AllowInsecureDevCredentials: envBool("RUSTFS_ALLOW_INSECURE_DEV_CREDENTIALS", false),
		},
		ChangeCheckEnabled:         envBool("CHANGECHECK_ENABLED", true),
		ChangeCheckConcurrency:     envInt("CHANGECHECK_WORKER_CONCURRENCY", 2),
		ChangeCheckScanIntervalSec: envInt("CHANGECHECK_SCAN_INTERVAL_SEC", 60),
		ChangeCheckFetchTimeoutSec: envInt("CHANGECHECK_FETCH_TIMEOUT_SEC", 20),
		VAPIDPublicKey:             os.Getenv("VAPID_PUBLIC_KEY"),
		VAPIDPrivateKey:            os.Getenv("VAPID_PRIVATE_KEY"),
		VAPIDSubject:               envOr("VAPID_SUBJECT", "mailto:foldex@localhost"),
		VAPIDAutoGenerate:          envBool("VAPID_AUTO_GENERATE", true),
		VAPIDStatePath:             envOr("VAPID_STATE_PATH", "/data/vapid.json"),
		FolderUnlockKey:            os.Getenv("FOLDER_UNLOCK_KEY"),
		FolderUnlockKeyPath:        envOr("FOLDER_UNLOCK_KEY_PATH", "/data/folder_unlock.key"),
		FolderUnlockAutoGenerate:   envBool("FOLDER_UNLOCK_AUTO_GENERATE", true),
	}
	if cfg.DBURL == "" {
		return cfg, errors.New("DB_URL is required")
	}
	if cfg.PreviewConcurrency < 1 {
		cfg.PreviewConcurrency = 1
	}
	cfg.ImageDecodeBudgetMB = envInt("IMAGE_DECODE_BUDGET_MB", defaultImageDecodeBudgetMB)
	if cfg.ImageDecodeBudgetMB <= 0 {
		cfg.ImageDecodeBudgetMB = defaultImageDecodeBudgetMB
	}
	if cfg.ChangeCheckConcurrency < 1 {
		cfg.ChangeCheckConcurrency = 2
	}
	cfg.PreviewConcurrency, cfg.ChangeCheckConcurrency = resourcebudget.FitBackgroundWorkers(
		cfg.PreviewConcurrency, cfg.ChangeCheckConcurrency, resourcebudget.PoolMaxConns)
	cfg.normalizeAuth()
	cfg.normalizeMail()
	if err := cfg.validateSecureDefaults(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// normalizeAuth clamps the session knobs and derives the cookie Secure flag.
//
// Clamping rather than rejecting: these are tuning values, and an operator who
// typos AUTH_ACCESS_TTL_MIN=0 should get the default, not a backend that
// refuses to boot. The one value with a security floor is the absolute TTL,
// which must exceed the sliding refresh TTL or the ceiling it exists to impose
// would be lower than the window it caps.
func (c *Config) normalizeAuth() {
	if c.AuthAccessTTLMin < 1 {
		c.AuthAccessTTLMin = 15
	}
	if c.AuthRefreshTTLDays < 1 {
		c.AuthRefreshTTLDays = 30
	}
	if c.AuthAbsoluteTTLDays < c.AuthRefreshTTLDays {
		c.AuthAbsoluteTTLDays = c.AuthRefreshTTLDays
	}
	// A negative grace would classify every racing tab as a replay and sign the
	// user out at random; an unbounded one would let a genuinely stolen token be
	// replayed indefinitely.
	if c.AuthRefreshGraceSec < 0 {
		c.AuthRefreshGraceSec = 0
	}
	if c.AuthRefreshGraceSec > 60 {
		c.AuthRefreshGraceSec = 60
	}
	if c.AuthSweepIntervalMin < 1 {
		c.AuthSweepIntervalMin = 60
	}
	if c.AuthSweepRetainDays < 1 {
		c.AuthSweepRetainDays = 7
	}

	// Secure is not read from the environment. Getting it wrong is a silent,
	// baffling failure — a Secure cookie over plain HTTP is dropped by the
	// browser without a word, so login "succeeds" and the very next request is
	// anonymous. So it is derived; the question is derived FROM WHAT.
	//
	// From AUTH_PUBLIC_URL, because the only thing that decides whether Secure
	// is correct is the scheme of the origin THE BROWSER talks to. The bind
	// address answers a different question — "is the backend reachable from the
	// network?" — and the two disagree in exactly the topology this project
	// recommends: the binary on 127.0.0.1 with nginx terminating TLS in front.
	// There the bind heuristic concludes "dev, plain HTTP" and ships session
	// cookies with no Secure flag to a browser that is on HTTPS, so any http://
	// request to that host puts them on the wire in cleartext — nginx's 301
	// arrives only after the request carrying them has already been sent.
	//
	// Read from the ENVIRONMENT, not from c.AuthPublicURL, and the distinction
	// is load-bearing: that field carries a default of http://localhost:9088,
	// which is a guess about where links should point, not a statement that the
	// browser is on plain HTTP. Trusting the defaulted value would turn Secure
	// OFF for every deployment that binds 0.0.0.0 without configuring a public
	// URL — a worse regression than the bug being fixed. Only an operator who
	// explicitly wrote http:// has declared plain HTTP; everyone else falls
	// back to the bind heuristic, which is the plain-HTTP dev server the
	// footgun warning above is about.
	if scheme, ok := urlScheme(os.Getenv("AUTH_PUBLIC_URL")); ok {
		c.AuthCookieSecure = scheme == "https"
	} else {
		c.AuthCookieSecure = !isLocalBind(c.BindAddr)
	}

	// The issuer is what an authenticator app shows next to the code. Falling
	// back to the public URL's host beats a hardcoded "Foldex": a user running
	// two instances would otherwise get two indistinguishable entries and no
	// way to tell which code belongs to which.
	if c.AuthTOTPIssuer == "" {
		c.AuthTOTPIssuer = issuerFromURL(c.AuthPublicURL)
	}
}

// GoogleRedirectURL is the callback URI, derived from the public origin.
//
// Derived rather than configured so it cannot drift from the origin the invite
// and reset links already use. This exact string must also be registered in the
// Google Cloud console — Google compares it byte for byte, and a trailing slash
// or an http/https mismatch produces a redirect_uri_mismatch that says nothing
// about which of the two sides is wrong.
func (c Config) GoogleRedirectURL() string {
	return strings.TrimRight(c.AuthPublicURL, "/") + "/api/auth/oauth/google/callback"
}

// issuerFromURL reduces a public URL to a display label.
func issuerFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "Foldex"
	}
	host := u.Hostname()
	if host == "" {
		return "Foldex"
	}
	// A colon in the issuer breaks the otpauth:// label grammar, which uses it
	// as the issuer/account separator — some apps then display the account name
	// as part of the issuer. Hostname() already dropped the port; this guards
	// the remaining exotic cases.
	return "Foldex (" + strings.ReplaceAll(host, ":", "-") + ")"
}

func mailFromEnv() MailConfig {
	return MailConfig{
		Driver:             envOr("MAIL_DRIVER", "log"),
		Host:               os.Getenv("MAIL_HOST"),
		Port:               envInt("MAIL_PORT", 587),
		Username:           os.Getenv("MAIL_USERNAME"),
		Password:           os.Getenv("MAIL_PASSWORD"),
		From:               envOr("MAIL_FROM", "foldex@localhost"),
		FromName:           envOr("MAIL_FROM_NAME", "Foldex"),
		STARTTLS:           envBool("MAIL_STARTTLS", true),
		TLS:                envBool("MAIL_TLS", false),
		InsecureSkipVerify: envBool("MAIL_INSECURE_SKIP_VERIFY", false),
		Transport:          envOr("MAIL_TRANSPORT", MailTransportInproc),
		AMQPURL:            os.Getenv("AMQP_URL"),
		AMQPExchange:       envOr("AMQP_EXCHANGE", "foldex.mail"),
		AMQPQueue:          envOr("AMQP_QUEUE", "foldex.mail.send"),
		AMQPRoutingKey:     envOr("AMQP_ROUTING_KEY", "send"),
		AllowPlaintextAMQP: envBool("AMQP_ALLOW_PLAINTEXT", false),
		AMQPPrefetch:       envInt("AMQP_PREFETCH", 4),
		OutboxBatch:        envInt("MAIL_OUTBOX_BATCH", 32),
		OutboxPollSec:      envInt("MAIL_OUTBOX_POLL_SEC", 5),
	}
}

// LoadMailer reads what cmd/mailer needs, and nothing else.
//
// A separate entry point rather than Load with a relaxed check, because the
// difference is the point: the worker must boot WITHOUT a DB_URL. Requiring one
// it never opens would push operators into handing the process that decrypts
// reset links a database credential too — undoing the isolation the separate
// binary exists to create.
//
// The bind-related refusals in validateSecureDefaults are skipped for the same
// reason: this process listens on nothing.
func LoadMailer() (Config, error) {
	cfg := Config{
		Mail:                  mailFromEnv(),
		AuthEncryptionKey:     os.Getenv("AUTH_ENCRYPTION_KEY"),
		AuthEncryptionKeyPath: envOr("AUTH_ENCRYPTION_KEY_PATH", "/data/auth_encryption.key"),
	}
	cfg.normalizeMail()
	if err := cfg.validateMailTransport(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// normalizeMail clamps the relay and broker throughput knobs.
//
// Clamped rather than rejected, for the same reason as the session knobs: these
// are tuning values with no security floor. The one mail setting that DOES
// refuse — an unknown MAIL_TRANSPORT — is in validateSecureDefaults, because
// there the wrong answer is a silent downgrade rather than a slow one.
func (c *Config) normalizeMail() {
	if c.Mail.Transport == "" {
		c.Mail.Transport = MailTransportInproc
	}
	// Unset or nonsensical gets the DEFAULT, not the floor: 0 and -5 are both
	// "the operator did not mean this", and answering with 1 would quietly
	// serialize every send on an instance that asked for nothing of the sort.
	if c.Mail.AMQPPrefetch < 1 {
		c.Mail.AMQPPrefetch = 4
	}
	if c.Mail.AMQPPrefetch > 64 {
		c.Mail.AMQPPrefetch = 64
	}
	if c.Mail.OutboxBatch < 1 {
		c.Mail.OutboxBatch = 32
	}
	if c.Mail.OutboxBatch > 512 {
		c.Mail.OutboxBatch = 512
	}
	if c.Mail.OutboxPollSec < 1 {
		c.Mail.OutboxPollSec = 5
	}
	if c.Mail.OutboxPollSec > 300 {
		c.Mail.OutboxPollSec = 300
	}
}

// validateSecureDefaults refuses to boot when the API would be network-
// reachable without authentication. CORS is NOT authentication — a restricted
// origin list does not stop curl/scripts from hitting the API.
//
// Loopback binds (127.0.0.1 / ::1 / localhost) may disable auth for the
// single-user local threat model. Any non-loopback bind requires
// AUTH_ENABLED=1.
func (c Config) validateSecureDefaults() error {
	if !c.ObjectStore.AllowInsecureDevCredentials &&
		(c.ObjectStore.SecretKey == "rustfsadmin" || c.ObjectStore.SecretKey == "foldex-change-me") {
		return errors.New(
			"insecure config: RustFS credential placeholder refused; run make env to generate credentials " +
				"or explicitly set RUSTFS_ALLOW_INSECURE_DEV_CREDENTIALS=1 for isolated local development",
		)
	}
	// The question this asks is "can anyone who reaches the port read the
	// data". AUTH_ENABLED answers it properly: it does not merely gate the
	// surface, it identifies the caller and scopes every row to them. The
	// historical SHARED_SECRET perimeter answered nothing (it identified
	// nobody) and was removed.
	if !isLocalBind(c.BindAddr) && !c.AuthEnabled {
		return errors.New(
			"insecure config: BACKEND_BIND=" + c.BindAddr +
				" (non-loopback) with AUTH_ENABLED=0 — " +
				"every request would be attributed to the bootstrap administrator " +
				"with no credential at all. Turn AUTH_ENABLED on, or bind to 127.0.0.1",
		)
	}
	// MAIL_INSECURE_SKIP_VERIFY exists for a self-signed dev SMTP server. Aimed
	// at a real host it silently turns TLS into obfuscation: the connection is
	// encrypted to whoever answered, which for an active attacker is them. The
	// credential riding on it is the SMTP password, and the payload is invite
	// and password-reset links.
	if c.Mail.InsecureSkipVerify && !isLocalBind(c.Mail.Host) {
		return errors.New(
			"insecure config: MAIL_INSECURE_SKIP_VERIFY=1 with MAIL_HOST=" + c.Mail.Host +
				" (non-loopback) — certificate verification may only be disabled for a local test server",
		)
	}
	if err := c.validateMailTransport(); err != nil {
		return err
	}
	return nil
}

// defaultPostgresPassword is the literal docker-compose.db.yml and legacy
// .env.example shipped. Anything that can reach the
// `foldex` docker network and lands a foothold in one container reads and
// writes the whole database with it.
const defaultPostgresPassword = "foldex"

// InsecureDBPasswordWarning reports (as a boot log line) that DB_URL still
// embeds the known default Postgres password. It WARNS rather than refusing:
// an existing volume was initialized with that password and a boot check
// cannot re-key it — breaking boot would trade a defense-in-depth gap for an
// outage on every upgraded install. Empty means nothing to say.
func (c Config) InsecureDBPasswordWarning() string {
	u, err := url.Parse(c.DBURL)
	if err != nil || u.User == nil {
		return ""
	}
	if pw, _ := u.User.Password(); pw != defaultPostgresPassword {
		return ""
	}
	return "DB_URL uses the DEFAULT Postgres password '" + defaultPostgresPassword + "' — any process " +
		"on the docker network can read and write the whole database. Choose a new password, " +
		"rotate the existing PostgreSQL role, and update POSTGRES_PASSWORD and any DB_URL override " +
		"to match before restarting. make env preserves already configured passwords."
}

// validateMailTransport refuses the three ways the broker wiring fails quietly.
func (c Config) validateMailTransport() error {
	// Empty is UNSET, not unknown. normalizeMail fills it in on the Load path,
	// but this function must not depend on having run after it: the guard is
	// about an operator typing a transport that does not exist, and reading a
	// zero-valued Config as a typo would refuse a configuration nobody wrote.
	switch c.Mail.Transport {
	case "", MailTransportInproc:
		return nil
	case MailTransportAMQP:
	default:
		return errors.New(
			"insecure config: unknown MAIL_TRANSPORT=" + c.Mail.Transport +
				` (want "inproc" or "amqp")`,
		)
	}
	// Falling back to inproc here would be the worst outcome: mail would keep
	// working, so nothing looks broken, while every message an operator expects
	// to see on the broker is instead sent by the backend they scaled workers
	// away from.
	if strings.TrimSpace(c.Mail.AMQPURL) == "" {
		return errors.New("insecure config: MAIL_TRANSPORT=amqp requires AMQP_URL")
	}
	// The message on the wire is sealed, but the URL's own credential is not,
	// and neither is the routing metadata. Plaintext AMQP to a remote broker
	// puts the broker password on the network in clear, exactly as
	// MAIL_INSECURE_SKIP_VERIFY does for SMTP.
	if host, ok := amqpHost(c.Mail.AMQPURL); ok && !isLocalBind(host) {
		if !c.Mail.AllowPlaintextAMQP {
			return errors.New(
				"insecure config: AMQP_URL uses amqp:// against a non-loopback host (" + host +
					") — use amqps:// so the broker credential is not sent in clear, or set" +
					" AMQP_ALLOW_PLAINTEXT=1 if the broker sits on a private network you control",
			)
		}
		// The opt-in is a statement about the NETWORK, so it is checked against
		// the network rather than taken on faith. A literal public address is
		// refused even with the flag set: nothing an operator declares can make
		// 203.0.113.4 internal, and the realistic way to arrive at one is a typo
		// in an octet — which without this branch would ship the broker password
		// to a stranger, silently, on every publish.
		//
		// A HOSTNAME is accepted on the operator's word. Resolving it here would
		// put DNS on the boot path, and the answer could change afterwards
		// anyway, so the check would buy less than it costs.
		if ip := net.ParseIP(host); ip != nil && !privatenet.IsOperatorNetwork(ip) {
			return errors.New(
				"insecure config: AMQP_ALLOW_PLAINTEXT=1 does not cover the PUBLIC address " + host +
					" — plaintext amqp:// is permitted only to a private network",
			)
		}
	}
	return nil
}

// amqpHost reports the hostname of a PLAINTEXT amqp:// URL. The second return
// is false for amqps:// and for anything unparseable — an unparseable URL is
// the dialer's problem to report, and reporting it here would mean echoing a
// string that carries the broker password.
func amqpHost(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "amqp" {
		return "", false
	}
	return u.Hostname(), true
}

// urlScheme reports the scheme of a configured absolute URL.
//
// It refuses anything that is not http or https rather than reporting whatever
// it parsed: a typo'd or relative AUTH_PUBLIC_URL must fall back to the bind
// heuristic, not silently decide the cookie policy from a scheme nobody meant
// to set.
func urlScheme(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", false
	}
	switch u.Scheme {
	case "http", "https":
		return u.Scheme, true
	}
	return "", false
}

func isLocalBind(addr string) bool {
	switch addr {
	case "", "127.0.0.1", "localhost", "::1", "[::1]":
		return true
	}
	return false
}

// PlaintextBrokerWarning describes the degraded posture when AMQP_ALLOW_PLAINTEXT
// is actually in force, or "" when it is not. Empty means nothing to say: the
// flag off, a TLS broker, or a loopback one.
//
// It exists because a posture relaxed by configuration has to leave a trace.
// The same reasoning already applies to an empty TRUSTED_PROXY_IPS on a
// non-loopback bind (internal/server/router.go), and for the same reason: the
// operator who set the flag knows, but the person reading the logs six months
// later during an incident does not, and nothing else in the system would tell
// them the broker credential is crossing the network in clear.
func (c Config) PlaintextBrokerWarning() string {
	if !c.Mail.UsesBroker() || !c.Mail.AllowPlaintextAMQP {
		return ""
	}
	host, ok := amqpHost(c.Mail.AMQPURL)
	if !ok || isLocalBind(host) {
		return ""
	}
	return "AMQP_ALLOW_PLAINTEXT=1 is in force: the broker credential in AMQP_URL " +
		"crosses the network to " + host + " in clear, and so does the routing " +
		"metadata. The sealed message payload is unaffected. Use amqps:// once the " +
		"broker offers TLS."
}

// envFirst returns the first non-empty env among keys, else def.
func envFirst(primary, legacy, def string) string {
	if v := os.Getenv(primary); v != "" {
		return v
	}
	if v := os.Getenv(legacy); v != "" {
		return v
	}
	return def
}

func envBoolFirst(primary, legacy string, def bool) bool {
	if v := os.Getenv(primary); v != "" {
		if b, ok := parseBoolEnv(v); ok {
			return b
		}
	}
	if v := os.Getenv(legacy); v != "" {
		if b, ok := parseBoolEnv(v); ok {
			return b
		}
	}
	return def
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envBool(k string, def bool) bool {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	if b, ok := parseBoolEnv(v); ok {
		return b
	}
	// An unrecognized value is a typo or an unfamiliar idiom ("on"), and
	// silently mapping it to false would turn security knobs (2FA-for-admins,
	// STARTTLS) OFF with no boot-time signal — warn and keep the default.
	slog.Warn("config: unrecognized boolean env value, using default",
		"key", k, "value", v, "default", def)
	return def
}

// parseBoolEnv is the one boolean spelling policy shared by envBool and
// envBoolFirst: strconv.ParseBool plus the "yes" idiom envBool always
// accepted. The second return reports whether the value was recognized.
func parseBoolEnv(raw string) (bool, bool) {
	v := strings.TrimSpace(raw)
	if b, err := strconv.ParseBool(v); err == nil {
		return b, true
	}
	if strings.EqualFold(v, "yes") {
		return true, true
	}
	return false, false
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := parts[:0]
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
