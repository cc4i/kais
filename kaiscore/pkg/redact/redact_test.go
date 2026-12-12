package redact_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

func TestSafeProjectionStripsSensitiveFieldsByDefault(t *testing.T) {
	t.Parallel()

	scrubber, err := redact.NewScrubber(redact.Options{
		Mode:             engine.RedactionSafeProjection,
		AllowDeepContext: false,
	})
	if err != nil {
		t.Fatalf("NewScrubber: %v", err)
	}

	// 1. Secret: data & stringData replaced with byte-length placeholders
	rawSecretVal := "super-secret-db-password-998877"
	secretDoc := engine.ResourceDoc{
		APIVersion: "v1",
		Kind:       "Secret",
		Ref:        engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "db-creds"},
		Raw: map[string]any{
			"apiVersion": "v1",
			"kind":       "Secret",
			"type":       "Opaque",
			"metadata": map[string]any{
				"name":      "db-creds",
				"namespace": "prod",
				"managedFields": []any{
					map[string]any{"manager": "kubectl"},
				},
			},
			"data": map[string]any{
				"password": base64.StdEncoding.EncodeToString([]byte(rawSecretVal)),
			},
			"stringData": map[string]any{ //nolint:gosec // synthetic Secret fixture for redaction test
				"dsn": "postgres://admin:topsecret@db.internal:5432/app",
			},
		},
	}
	secretJSON, err := scrubber.ProjectJSON(secretDoc)
	if err != nil {
		t.Fatalf("ProjectJSON: %v", err)
	}
	if strings.Contains(secretJSON, rawSecretVal) || strings.Contains(secretJSON, "topsecret") {
		t.Fatalf("Secret projection leaked raw secret: %s", secretJSON)
	}
	if !strings.Contains(secretJSON, "<REDACTED:") || !strings.Contains(secretJSON, "bytes>") {
		t.Errorf("expected byte-length placeholder in Secret projection, got: %s", secretJSON)
	}
	if strings.Contains(secretJSON, "managedFields") {
		t.Errorf("expected managedFields to be stripped: %s", secretJSON)
	}

	// 2. Pod: strips managedFields + last-applied-configuration; retains env key names ONLY
	podDoc := engine.ResourceDoc{
		APIVersion: "v1",
		Kind:       "Pod",
		Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-api-1"},
		Raw: map[string]any{
			"apiVersion": "v1",
			"kind":       "Pod",
			"metadata": map[string]any{
				"name":      "checkout-api-1",
				"namespace": "prod",
				"labels":    map[string]any{"app": "checkout-api"},
				"annotations": map[string]any{
					"kubectl.kubernetes.io/last-applied-configuration": `{"secret":"leaked-last-applied"}`,
					"prometheus.io/scrape":                             "true",
				},
				"managedFields": []any{map[string]any{"manager": "kube-controller-manager"}},
			},
			"spec": map[string]any{
				"nodeName": "node-1",
				"containers": []any{
					map[string]any{
						"name":  "app",
						"image": "gcr.io/acme/checkout:v1.2.3",
						"ports": []any{map[string]any{"containerPort": 8080}},
						"env": []any{
							map[string]any{"name": "LOG_LEVEL", "value": "debug-literal-value"},
							map[string]any{"name": "STRIPE_SECRET", "value": "sk_live_verysecretvalue123456"},
						},
					},
				},
			},
			"status": map[string]any{"phase": "Running"},
		},
	}
	podJSONBytes, _ := json.Marshal(scrubber.Project(podDoc))
	podJSON := string(podJSONBytes)
	if strings.Contains(podJSON, "leaked-last-applied") || strings.Contains(podJSON, "last-applied-configuration") {
		t.Errorf("Pod projection leaked last-applied-configuration: %s", podJSON)
	}
	if strings.Contains(podJSON, "managedFields") {
		t.Errorf("Pod projection leaked managedFields: %s", podJSON)
	}
	if strings.Contains(podJSON, "debug-literal-value") || strings.Contains(podJSON, "sk_live_verysecretvalue123456") {
		t.Errorf("Pod SafeProjection leaked literal env values: %s", podJSON)
	}
	if !strings.Contains(podJSON, "LOG_LEVEL") || !strings.Contains(podJSON, "STRIPE_SECRET") {
		t.Errorf("Pod SafeProjection must preserve env key names: %s", podJSON)
	}
	if !strings.Contains(podJSON, "gcr.io/acme/checkout:v1.2.3") {
		t.Errorf("Pod SafeProjection must preserve container image: %s", podJSON)
	}

	// 3. ConfigMap: omits body values in SafeProjection default mode
	cmDoc := engine.ResourceDoc{
		APIVersion: "v1",
		Kind:       "ConfigMap",
		Ref:        engine.ResourceRef{Version: "v1", Resource: "configmaps", Namespace: "prod", Name: "app-cfg"},
		Raw: map[string]any{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata":   map[string]any{"name": "app-cfg", "namespace": "prod"},
			"data": map[string]any{
				"app.yaml": "db_password: hidden-cm-value\nfeature_flag: true\n",
			},
		},
	}
	cmJSONBytes, _ := json.Marshal(scrubber.Project(cmDoc))
	cmJSON := string(cmJSONBytes)
	if strings.Contains(cmJSON, "hidden-cm-value") || strings.Contains(cmJSON, "feature_flag") {
		t.Errorf("ConfigMap SafeProjection must omit body values by default: %s", cmJSON)
	}
	if !strings.Contains(cmJSON, "app.yaml") {
		t.Errorf("ConfigMap SafeProjection should keep key names: %s", cmJSON)
	}
}

func TestAdversarial50VectorLeakSuite(t *testing.T) {
	t.Parallel()

	scrubber, err := redact.NewScrubber(redact.Options{
		Mode:             engine.RedactionDeepScrubbed,
		AllowDeepContext: true,
		CustomPatterns:   []string{`ACME-CUSTOM-[A-Z0-9]{12}`},
	})
	if err != nil {
		t.Fatalf("NewScrubber: %v", err)
	}

	type vector struct {
		name   string
		input  string
		secret string
	}

	vectors := []vector{
		{"01_jwt_hs256", "auth=eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkFkbWluIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c", "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"},
		{"02_jwt_rs256", "token: eyJhbGciOiJSUzI1NiJ9.eyJpc3MiOiJrOHMtYXBpIn0.dGhpcy1pcy1hLXNpZ25hdHVyZS05OTg4Nzc", "dGhpcy1pcy1hLXNpZ25hdHVyZS05OTg4Nzc"},
		{"03_pem_rsa_key", "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA7secretRSAbody1234567890\n-----END RSA PRIVATE KEY-----", "7secretRSAbody1234567890"},
		{"04_pem_ec_key", "-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIPecPrivateKeyBody9876543210\n-----END EC PRIVATE KEY-----", "IPecPrivateKeyBody9876543210"},
		{"05_pem_pkcs8_key", "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjSecretPKCS8\n-----END PRIVATE KEY-----", "SecretPKCS8"},
		{"06_pem_openssh_key", "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAOpenSSHSecretBody\n-----END OPENSSH PRIVATE KEY-----", "OpenSSHSecretBody"},
		{"07_aws_access_key", "aws_access_key_id=AKIAIOSFODNN7EXAMPLE", "AKIAIOSFODNN7EXAMPLE"},
		{"08_aws_sts_key", "temp_key=ASIAIOSFODNN7TEMPKEY", "ASIAIOSFODNN7TEMPKEY"},
		{"09_aws_secret_kv", "AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"},
		{"10_gcp_api_key", "key=AIzaSyD4FakeGcpApiKey1234567890abcdefgh", "AIzaSyD4FakeGcpApiKey1234567890abcdefgh"},
		{"11_gcp_oauth_token", "access_token=ya29.a0AfH6SMBxFakeGoogleOauthToken1234567890", "ya29.a0AfH6SMBxFakeGoogleOauthToken1234567890"},
		{"12_github_pat_classic", "GH_TOKEN=ghp_1234567890abcdefghijklmnopqrstuvwxyz", "ghp_1234567890abcdefghijklmnopqrstuvwxyz"},
		{"13_github_oauth", "token=gho_abcdef1234567890abcdef1234567890abcd", "gho_abcdef1234567890abcdef1234567890abcd"},
		{"14_github_fine_grained", "auth=github_pat_11ABCDEFG01234567890_secretTokenBodyXYZ", "github_pat_11ABCDEFG01234567890_secretTokenBodyXYZ"},
		{"15_slack_bot_token", "SLACK=xoxb-123456789012-1234567890123-FakeSlackBotTokenXYZ", "FakeSlackBotTokenXYZ"},
		{"16_slack_user_token", "SLACK_USER=xoxp-999999999999-888888888888-FakeSlackUserToken99", "FakeSlackUserToken99"},
		{"17_slack_app_token", "SLACK_APP=xoxa-2-111111111-FakeSlackAppToken8888", "FakeSlackAppToken8888"},
		{"18_openai_api_key", "key=sk-proj-AbCdEfGhIjKlMnOpQrStUvWxYz0123456789", "sk-proj-AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"},
		{"19_anthropic_api_key", "ANTHROPIC_API_KEY=sk-ant-api03-FakeAnthropicKey1234567890abcdef", "sk-ant-api03-FakeAnthropicKey1234567890abcdef"},
		{"20_stripe_live_key", "STRIPE=sk_live_51FakeStripeLiveSecretKey9876543210", "sk_live_51FakeStripeLiveSecretKey9876543210"},
		{"21_basic_auth_postgres", "url=postgres://dbuser:PgPassw0rd99@db.prod.svc:5432/orders", "PgPassw0rd99"},
		{"22_basic_auth_mysql", "url=mysql://root:MySqlRootPass88@10.0.0.5:3306/billing", "MySqlRootPass88"},
		{"23_basic_auth_redis", "url=redis://default:RedisSecret77@redis.prod:6379/0", "RedisSecret77"},
		{"24_basic_auth_https", "repo=https://ci-bot:GitBasicPass66@git.internal/org/repo.git", "GitBasicPass66"},
		{"25_basic_auth_amqp", "broker=amqp://guest:RabbitPass55@mq.prod:5672/", "RabbitPass55"},
		{"26_bearer_header_colon", "Authorization: Bearer super_secret_bearer_token_445566", "super_secret_bearer_token_445566"},
		{"27_bearer_header_lower", "authorization=bearer another_secret_token_77889900", "another_secret_token_77889900"},
		{"28_basic_header", "Authorization: Basic dXNlcjpzdXBlcnNlY3JldA==", "dXNlcjpzdXBlcnNlY3JldA=="},
		{"29_standalone_bearer", "upstream failed with Bearer mF_9.B5f-4.1JqM_secret9911", "mF_9.B5f-4.1JqM_secret9911"},
		{"30_kv_password", `db_password="MyHardcodedPassword123!"`, "MyHardcodedPassword123!"},
		{"31_kv_passwd", "passwd: linuxShadowSecret456", "linuxShadowSecret456"},
		{"32_kv_pwd", "DB_PWD=ShortSecret789", "ShortSecret789"},
		{"33_kv_api_key", `{"api_key": "live_api_key_secret_abc123"}`, "live_api_key_secret_abc123"},
		{"34_kv_apikey_camel", `{"apiKey": "camelCaseApiKeySecret999"}`, "camelCaseApiKeySecret999"},
		{"35_kv_client_secret", "client_secret=oauthClientSecretVal888", "oauthClientSecretVal888"},
		{"36_kv_access_token", "access_token: internalAccessTok777", "internalAccessTok777"},
		{"37_kv_refresh_token", "refresh_token=internalRefreshTok666", "internalRefreshTok666"},
		{"38_kv_private_key_id", `"private_key_id": "a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6"`, "a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6"},
		{"39_kv_dsn", "DSN=sqlserver://sa:SqlPass123@10.0.1.2:1433", "SqlPass123"},
		{"40_kv_conn_str", `connection_string="Server=db;Uid=sa;Pwd=ConnStrSecret321"`, "ConnStrSecret321"},
		{"41_kv_cookie", "Set-Cookie: session_id=sess_99887766554433221100", "sess_99887766554433221100"},
		{"42_kv_credential", "credential=vaultRootCred555", "vaultRootCred555"},
		{"43_kv_secret_yaml", "webhook_secret: whsec_FakeWebhookSigningKey998877", "whsec_FakeWebhookSigningKey998877"},
		{"44_kv_token_query", "GET /callback?token=queryParamSecretToken12345 HTTP/1.1", "queryParamSecretToken12345"},
		{"45_kv_auth_header_json", `{"auth_token": "jsonAuthTokenSecret8877"}`, "jsonAuthTokenSecret8877"},
		{"46_custom_org_pattern", "x-org-id=ACME-CUSTOM-9A8B7C6D5E4F", "ACME-CUSTOM-9A8B7C6D5E4F"},
		{"47_high_entropy_b64", "raw_blob K9mP2xQ7vL4nR8wT1yB6cF3hJ5dG0sA9zE8uI2oK4pM=", "K9mP2xQ7vL4nR8wT1yB6cF3hJ5dG0sA9zE8uI2oK4pM="},
		{"48_high_entropy_hex", "sig=9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"},
		{"49_k8s_sa_token_json", `{"token": "eyJhbGciOiJSUzI1NiIsImtpZCI6ImFiYyJ9.eyJpc3MiOiJrdWJlcm5ldGVzL3NlcnZpY2VhY2NvdW50In0.FakeK8sServiceAccountSignature123456"}`, "FakeK8sServiceAccountSignature123456"},
		{"50_helm_secret_blob", "sh.helm.release.v1.payments.v3=" + base64.StdEncoding.EncodeToString([]byte("H4sIAAAAAAAA/fakeHelmSecretPayload998877665544332211")), "H4sIAAAAAAAA"},
	}

	if len(vectors) != 50 {
		t.Fatalf("expected exactly 50 adversarial vectors, got %d", len(vectors))
	}

	for _, v := range vectors {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			scrubbed := scrubber.ScrubText(v.input)
			if strings.Contains(scrubbed, v.secret) {
				t.Errorf("vector %s leaked secret %q in scrubbed output: %q", v.name, v.secret, scrubbed)
			}
			if !scrubber.HasUnredactedSecret(v.input) {
				t.Errorf("vector %s: HasUnredactedSecret returned false on raw input", v.name)
			}
		})
	}

	// Verify benign K8s diagnostics & sha256 image digests are preserved without false redaction
	benign := "Pod prod/checkout-api-7f8b9c Image gcr.io/acme/app@sha256:deadbeef0123456789abcdef0123456789abcdef0123456789abcdef01234567 ExitCode 137 OOMKilled"
	if got := scrubber.ScrubText(benign); got != benign {
		t.Errorf("benign K8s diagnostic was altered:\n got: %q\nwant: %q", got, benign)
	}
	if scrubber.HasUnredactedSecret(benign) {
		t.Errorf("HasUnredactedSecret returned true on benign diagnostic")
	}

	// Verify Secret values remain redacted even when AllowDeepContext=true
	helmSecret := engine.ResourceDoc{
		APIVersion: "v1",
		Kind:       "Secret",
		Ref:        engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "sh.helm.release.v1.payments.v3"},
		Raw: map[string]any{
			"apiVersion": "v1",
			"kind":       "Secret",
			"type":       "helm.sh/release.v1",
			"metadata":   map[string]any{"name": "sh.helm.release.v1.payments.v3", "namespace": "prod"},
			"data":       map[string]any{"release": base64.StdEncoding.EncodeToString([]byte("secret-helm-values-yaml"))},
		},
	}
	out, err := scrubber.ProjectJSON(helmSecret)
	if err != nil {
		t.Fatalf("ProjectJSON: %v", err)
	}
	if strings.Contains(out, "secret-helm-values-yaml") || strings.Contains(out, base64.StdEncoding.EncodeToString([]byte("secret-helm-values-yaml"))) {
		t.Fatalf("Helm Secret leaked release blob even in deep mode: %s", out)
	}
	_ = fmt.Sprintf("verified %d vectors", len(vectors))
}

func TestDeepScrubbedModeWorkloadsAndValidationErrors(t *testing.T) {
	t.Parallel()

	if _, err := redact.NewScrubber(redact.Options{Mode: "invalid-mode"}); err == nil {
		t.Errorf("expected error for invalid redaction mode")
	}
	if _, err := redact.NewScrubber(redact.Options{CustomPatterns: []string{"[unclosed"}}); err == nil {
		t.Errorf("expected error for invalid custom regex")
	}

	deep, err := redact.NewScrubber(redact.Options{
		Mode:             engine.RedactionDeepScrubbed,
		AllowDeepContext: true,
	})
	if err != nil {
		t.Fatalf("NewScrubber deep: %v", err)
	}

	// ConfigMap deep mode scrubs sensitive keys and inline secrets while keeping safe fields
	cm := engine.ResourceDoc{
		APIVersion: "v1",
		Kind:       "ConfigMap",
		Ref:        engine.ResourceRef{Version: "v1", Resource: "configmaps", Namespace: "prod", Name: "cfg"},
		Annotations: map[string]string{
			"kubectl.kubernetes.io/last-applied-configuration": "strip-me",
			"auth_token": "strip-auth",
			"owner":      "sre-team",
		},
		Labels:     map[string]string{"app": "web"},
		Finalizers: []string{"example.io/keep"},
		OwnerRefs:  []engine.OwnerRef{{Kind: "Deployment", Name: "web"}},
		Raw: map[string]any{
			"data": map[string]any{ //nolint:gosec // synthetic ConfigMap fixture for redaction test
				"api_key":  "secret-key-val",
				"app.conf": "endpoint=https://svc.internal url=postgres://u:pw99@db:5432/x",
			},
			"binaryData": map[string]any{"blob": "AAAA"},
		},
	}
	cmJSON, err := deep.ProjectJSON(cm)
	if err != nil {
		t.Fatalf("ProjectJSON cm: %v", err)
	}
	if strings.Contains(cmJSON, "secret-key-val") || strings.Contains(cmJSON, "pw99") || strings.Contains(cmJSON, "strip-me") || strings.Contains(cmJSON, "strip-auth") {
		t.Fatalf("deep ConfigMap projection leaked secret: %s", cmJSON)
	}
	if !strings.Contains(cmJSON, "sre-team") || !strings.Contains(cmJSON, "binaryDataKeys") {
		t.Errorf("deep ConfigMap missing expected safe fields: %s", cmJSON)
	}

	// CronJob + Pod volumes + initContainers + env deep mode
	cj := engine.ResourceDoc{
		APIVersion: "batch/v1",
		Kind:       "CronJob",
		Ref:        engine.ResourceRef{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "nightly"},
		Raw: map[string]any{
			"spec": map[string]any{
				"schedule": "0 2 * * *",
				"jobTemplate": map[string]any{
					"spec": map[string]any{
						"template": map[string]any{
							"metadata": map[string]any{"labels": map[string]any{"job": "nightly"}},
							"spec": map[string]any{
								"initContainers": []any{map[string]any{"name": "init", "image": "busybox"}},
								"containers": []any{
									map[string]any{
										"name":  "run",
										"image": "gcr.io/acme/job:v1",
										"env": []any{
											map[string]any{"name": "MODE", "value": "batch"},
											map[string]any{"name": "DB_PASSWORD", "value": "never-emit-me"},
											map[string]any{"name": "REF", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "sec", "key": "k"}}},
										},
									},
								},
								"volumes": []any{
									map[string]any{"name": "v1", "persistentVolumeClaim": map[string]any{"claimName": "data"}},
									map[string]any{"name": "v2", "secret": map[string]any{"secretName": "sec"}},
									map[string]any{"name": "v3", "configMap": map[string]any{"name": "cfg"}},
								},
							},
						},
					},
				},
			},
		},
	}
	cjJSON, err := deep.ProjectJSON(cj)
	if err != nil {
		t.Fatalf("ProjectJSON cronjob: %v", err)
	}
	if strings.Contains(cjJSON, "never-emit-me") || !strings.Contains(cjJSON, "batch") || !strings.Contains(cjJSON, "claimName") {
		t.Errorf("unexpected CronJob projection: %s", cjJSON)
	}

	// Generic CRD spec scrubbing
	crd := engine.ResourceDoc{
		APIVersion: "custom.io/v1",
		Kind:       "Widget",
		Ref:        engine.ResourceRef{Group: "custom.io", Version: "v1", Resource: "widgets", Namespace: "prod", Name: "w1"},
		Raw: map[string]any{
			"spec": map[string]any{
				"token": "topsecret-crd-tok",
				"items": []any{"Bearer raw_tok_1234567890abcdef"},
			},
		},
	}
	crdJSON, _ := deep.ProjectJSON(crd)
	if strings.Contains(crdJSON, "topsecret-crd-tok") || strings.Contains(crdJSON, "raw_tok_1234567890abcdef") {
		t.Errorf("CRD projection leaked secret: %s", crdJSON)
	}
	if deep.ScrubText("") != "" || deep.HasUnredactedSecret("") {
		t.Errorf("empty string scrub failed")
	}
}

func TestProjectScrubsDocLabelsWhenRawOmitsMetadataLabels(t *testing.T) {
	t.Parallel()

	scrubber := redact.DefaultScrubber()
	origLabels := map[string]string{
		"app":   "payments",
		"token": "super-secret-value",
		"note":  "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig",
	}
	doc := engine.ResourceDoc{
		APIVersion: "v1",
		Kind:       "Pod",
		Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "api-1"},
		Labels:     origLabels,
		Raw:        map[string]any{},
	}

	gotJSON, err := scrubber.ProjectJSON(doc)
	if err != nil {
		t.Fatalf("ProjectJSON: %v", err)
	}
	if !strings.Contains(gotJSON, `"app": "payments"`) {
		t.Errorf("safe label lost: %s", gotJSON)
	}
	if strings.Contains(gotJSON, "super-secret-value") || strings.Contains(gotJSON, "eyJhbGciOiJIUzI1NiJ9") {
		t.Fatalf("doc.Labels leaked secret when doc.Raw omitted metadata.labels: %s", gotJSON)
	}
	if !strings.Contains(gotJSON, "<REDACTED>") {
		t.Errorf("expected <REDACTED> marker in labels: %s", gotJSON)
	}
	if origLabels["token"] != "super-secret-value" {
		t.Errorf("Project mutated caller's doc.Labels map")
	}
}

func TestScrubExplicitPatternsInlineKVAndDigestPreservation(t *testing.T) {
	t.Parallel()

	s, err := redact.NewScrubber(redact.Options{
		CustomPatterns: []string{`CORP_SECRET_[A-Z0-9]{6}`},
	})
	if err != nil {
		t.Fatalf("NewScrubber: %v", err)
	}

	// Explicit patterns scrub known secrets + custom patterns while leaving hex/high-entropy IDs intact.
	gitSHA := "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	if got := s.ScrubExplicitPatterns(gitSHA); got != gitSHA {
		t.Errorf("ScrubExplicitPatterns altered git SHA: got %q, want %q", got, gitSHA)
	}
	if s.HasExplicitSecret(gitSHA) {
		t.Errorf("HasExplicitSecret should return false for bare git SHA")
	}
	if s.HasExplicitSecret("") || s.ScrubExplicitPatterns("") != "" || s.ScrubInlineKV("") != "" {
		t.Errorf("empty input should be no-op across explicit/inline helpers")
	}

	withSecrets := "ghp_1234567890abcdefghij1234567890ab CORP_SECRET_ABC123 https://admin:s3cr3t@db.internal/app"
	scrubbed := s.ScrubExplicitPatterns(withSecrets)
	if strings.Contains(scrubbed, "ghp_1234567890") || strings.Contains(scrubbed, "CORP_SECRET_ABC123") || strings.Contains(scrubbed, "s3cr3t") {
		t.Errorf("ScrubExplicitPatterns leaked secret: %q", scrubbed)
	}
	if !s.HasExplicitSecret(withSecrets) {
		t.Errorf("HasExplicitSecret should return true for explicit secrets")
	}
	if s.HasExplicitSecret(scrubbed) {
		t.Errorf("HasExplicitSecret should return false after scrubbing: %q", scrubbed)
	}

	// ScrubInlineKV scrubs key=value / key: value pairs including tls-key, signing-key, auth, bearer
	// while preserving non-secret K8s keys like automountServiceAccountToken and secretName.
	inline := "--tls-key=super-private-val signing-key=abc123456 auth=my-auth-val bearer=tok-val-999 password=hunter2 automountServiceAccountToken: true secretName: app-tls"
	gotInline := s.ScrubInlineKV(inline)
	for _, leaked := range []string{"super-private-val", "abc123456", "my-auth-val", "tok-val-999", "hunter2"} {
		if strings.Contains(gotInline, leaked) {
			t.Errorf("ScrubInlineKV leaked %q in %q", leaked, gotInline)
		}
	}
	if !strings.Contains(gotInline, "automountServiceAccountToken: true") || !strings.Contains(gotInline, "secretName: app-tls") {
		t.Errorf("ScrubInlineKV corrupted non-secret K8s schema keys: %q", gotInline)
	}
	// Already-redacted standalone values remain untouched, while "<REDACTED> live-secret" prefix bypasses MUST be scrubbed.
	if already := "--token=<REDACTED>"; s.ScrubInlineKV(already) != already {
		t.Errorf("ScrubInlineKV modified already-redacted value: %q", s.ScrubInlineKV(already))
	}
	smuggled := `password="<REDACTED> live-secret-1" token=<REDACTED>live-secret-2`
	gotSmuggled := s.ScrubInlineKV(smuggled)
	if strings.Contains(gotSmuggled, "live-secret-1") || strings.Contains(gotSmuggled, "live-secret-2") {
		t.Errorf("ScrubInlineKV allowed <REDACTED> prefix bypass: %q", gotSmuggled)
	}

	// ScrubText preserves sha256:, sha384:, and sha512: OCI digests.
	digests := "img@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef " +
		"img@sha384:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef " +
		"img@sha512:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if got := s.ScrubText(digests); got != digests {
		t.Errorf("ScrubText altered OCI digests:\ngot:  %s\nwant: %s", got, digests)
	}
}

func TestSanitizeURLsInTextStripsCredentialsQueryAndFragments(t *testing.T) {
	t.Parallel()

	in := "failed calling https://admin:s3cr3t@api.example.com/v1/models?key=AIzaFakeKey123#frag and http://user@127.0.0.1:8080/path?token=xyz"
	got := redact.SanitizeURLsInText(in)
	for _, leaked := range []string{"admin", "s3cr3t", "AIzaFakeKey123", "token=xyz", "#frag"} {
		if strings.Contains(got, leaked) {
			t.Errorf("SanitizeURLsInText leaked %q in %q", leaked, got)
		}
	}
	if !strings.Contains(got, "https://<redacted>@api.example.com/v1/models?<redacted>") {
		t.Errorf("SanitizeURLsInText unexpected https output: %q", got)
	}
	if !strings.Contains(got, "http://<redacted>@127.0.0.1:8080/path?<redacted>") {
		t.Errorf("SanitizeURLsInText unexpected http output: %q", got)
	}
}

func TestExactSecretRingConcurrencyEvictionAndScrubberIntegration(t *testing.T) {
	t.Parallel()

	ring := redact.NewExactSecretRing()
	s, err := redact.NewScrubber(redact.Options{Mode: engine.RedactionSafeProjection})
	if err != nil {
		t.Fatalf("NewScrubber: %v", err)
	}
	s = s.WithExactSecretRing(ring)

	// Short strings (< 8 bytes) are ignored to avoid false positives.
	s.RegisterExactSecret("short")
	if got := s.ScrubText("value short stays intact"); got != "value short stays intact" {
		t.Fatalf("short secret altered output: %q", got)
	}

	// Register active + rotated opaque tokens (non-ya29 format to prove exact-ring coverage).
	tok1 := "opaque-gcp-tok-alpha-111111"
	tok2 := "opaque-gcp-tok-alpha-111111-extended"
	s.RegisterExactSecret(tok1)
	s.RegisterExactSecret(tok2)

	// Longest-first replacement ensures extended token does not leave trailing suffix.
	got := s.ScrubText("header=" + tok2 + " prev=" + tok1)
	if strings.Contains(got, tok1) || strings.Contains(got, "extended") {
		t.Fatalf("exact secret ring leaked token or suffix: %q", got)
	}
	if !s.HasExplicitSecret("prefix " + tok1) {
		t.Errorf("HasExplicitSecret should report true for registered exact secret")
	}

	// Bounded FIFO eviction keeps the newest 16 entries.
	for i := 3; i <= 18; i++ {
		s.RegisterExactSecret(fmt.Sprintf("opaque-tok-ring-%04d", i))
	}
	if gotEvicted := ring.Scrub("still " + tok1); gotEvicted != "still "+tok1 {
		t.Errorf("oldest token should have been evicted from bounded ring, got %q", gotEvicted)
	}
	if gotRecent := ring.Scrub("active opaque-tok-ring-0018"); strings.Contains(gotRecent, "opaque-tok-ring-0018") {
		t.Errorf("newest token was not scrubbed: %q", gotRecent)
	}

	// Concurrent Register + Scrub must pass under -race.
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 40 {
				tok := fmt.Sprintf("concurrent-tok-%02d-%03d", id, j)
				s.RegisterExactSecret(tok)
				_ = s.ScrubText("msg " + tok)
				_ = s.ScrubInlineKV("token=" + tok)
			}
		}(i)
	}
	wg.Wait()
}

func TestStripANSIRemovesEscapeSequencesAndControls(t *testing.T) {
	t.Parallel()

	in := "\x1b[31mERROR\x1b[0m \x1b]8;;https://evil.example\x07click\x1b]8;;\x07\r\nline2\t\x00\x07ok\x1bM!"
	got := redact.StripANSI(in)
	want := "ERROR click\nline2\tok!"
	if got != want {
		t.Fatalf("StripANSI = %q, want %q", got, want)
	}
}

func TestIsSensitiveKeyExemptsPaginationAndSchemaKeys(t *testing.T) {
	t.Parallel()

	for _, safeKey := range []string{
		"pageToken", "page_token", "nextPageToken", "next_page_token",
		"continuationToken", "continuation_token", "secretName", "secretKeyRef",
		"automountServiceAccountToken",
	} {
		if redact.IsSensitiveKey(safeKey) {
			t.Errorf("IsSensitiveKey(%q) = true, want false", safeKey)
		}
	}
	for _, secretKey := range []string{"token", "accessToken", "refresh_token", "apiKey", "password", "client_secret", "authorization"} {
		if !redact.IsSensitiveKey(secretKey) {
			t.Errorf("IsSensitiveKey(%q) = false, want true", secretKey)
		}
	}
}

func TestRegisterStaticSecretSurvivesExactSecretRingEvictions(t *testing.T) {
	t.Parallel()

	s, err := redact.NewScrubber(redact.Options{Mode: engine.RedactionSafeProjection})
	if err != nil {
		t.Fatalf("NewScrubber: %v", err)
	}

	// Short static secrets (< 8 bytes) are ignored to avoid false positives.
	s.RegisterStaticSecret("tiny")
	if got := s.ScrubText("tiny stays"); got != "tiny stays" {
		t.Fatalf("short static secret altered text: %q", got)
	}

	staticA := "saved-opaque-credential-alpha-1111"
	staticB := "saved-opaque-credential-alpha-1111-ext"
	s.RegisterStaticSecret(staticA)
	s.RegisterStaticSecrets(map[string]string{"KEY_B": staticB, "EMPTY": ""})

	// Rotate 25 dynamic tokens through ExactSecretRing (exceeding 16-slot capacity).
	for i := range 25 {
		s.RegisterExactSecret(fmt.Sprintf("dynamic-oauth-token-%04d", i))
	}

	// Static secrets must never be evicted, and longest-first replacement must leave no suffix.
	raw := "key=" + staticB + " alt=" + staticA + " oldest=dynamic-oauth-token-0000"
	gotText := s.ScrubText(raw)
	if strings.Contains(gotText, staticA) || strings.Contains(gotText, "-ext") {
		t.Fatalf("ScrubText leaked static secret after ring rotations: %q", gotText)
	}
	gotExplicit := s.ScrubExplicitPatterns("err calling " + staticA)
	if strings.Contains(gotExplicit, staticA) {
		t.Fatalf("ScrubExplicitPatterns leaked static secret: %q", gotExplicit)
	}
	gotInline := s.ScrubInlineKV("token=" + staticA)
	if strings.Contains(gotInline, staticA) {
		t.Fatalf("ScrubInlineKV leaked static secret: %q", gotInline)
	}
	if !s.HasExplicitSecret("prefix " + staticA) {
		t.Errorf("HasExplicitSecret should report true for static secret")
	}
	if !s.HasUnredactedSecret("prefix " + staticB) {
		t.Errorf("HasUnredactedSecret should report true for static secret")
	}

	// Concurrent RegisterStaticSecret + RegisterExactSecret + Scrub* must be race-free.
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 30 {
				sec := fmt.Sprintf("static-concurrent-%02d-%03d", id, j)
				s.RegisterStaticSecret(sec)
				s.RegisterExactSecret(fmt.Sprintf("dyn-concurrent-%02d-%03d", id, j))
				if out := s.ScrubText("leak " + sec + " and " + staticA); strings.Contains(out, sec) || strings.Contains(out, staticA) {
					t.Errorf("concurrent ScrubText leaked secret: %q", out)
				}
				_ = s.ScrubExplicitPatterns("explicit " + sec)
				_ = s.ScrubInlineKV("auth=" + sec)
			}
		}(g)
	}
	wg.Wait()
}
