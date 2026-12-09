package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/config"
)

func writeTempConfigFile(t *testing.T, yamlBody string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "kais.yaml")
	if err := os.WriteFile(path, []byte(yamlBody), 0o600); err != nil {
		t.Fatalf("write kais.yaml: %v", err)
	}
	return dir
}

func TestIsCloudMetadataHostBlocksUnspecifiedAndIMDS(t *testing.T) {
	t.Parallel()

	blocked := []string{
		"169.254.169.254",
		"169.254.0.1",
		"0.0.0.0",
		"0.1.2.3",
		"::",
		"[::]",
		"::ffff:0.0.0.0",
		"::ffff:169.254.169.254",
		"fe80::1",
		"fd00:ec2::254",
		"metadata.google.internal",
		"sub.metadata.google.internal",
		"metadata.goog",
	}
	for _, host := range blocked {
		if !config.IsCloudMetadataHost(host) {
			t.Errorf("IsCloudMetadataHost(%q) = false, want true", host)
		}
	}

	allowed := []string{
		"10.0.0.1",
		"127.0.0.1",
		"::1",
		"bastion.corp.internal",
		"192.168.1.10",
	}
	for _, host := range allowed {
		if config.IsCloudMetadataHost(host) {
			t.Errorf("IsCloudMetadataHost(%q) = true, want false", host)
		}
	}
}

func TestRemoteConfigSSRFMetadataSymlinkPermsAndAirgapValidation(t *testing.T) {
	t.Parallel()

	secDir := t.TempDir()
	validKey := filepath.Join(secDir, "id_ed25519")
	validKnownHosts := filepath.Join(secDir, "known_hosts")
	validCA := filepath.Join(secDir, "ca.crt")
	validCert := filepath.Join(secDir, "client.crt")
	validHubbleKey := filepath.Join(secDir, "client.key")
	looseKey := filepath.Join(secDir, "loose_key")
	outsideFile := filepath.Join(secDir, "real_secret")
	symKey := filepath.Join(secDir, "sym_key")
	symCA := filepath.Join(secDir, "sym_ca")

	for _, f := range []struct {
		path string
		perm os.FileMode
	}{
		{validKey, 0o600},
		{validKnownHosts, 0o644},
		{validCA, 0o644},
		{validCert, 0o644},
		{validHubbleKey, 0o600},
		{looseKey, 0o644},
		{outsideFile, 0o600},
	} {
		if err := os.WriteFile(f.path, []byte("test"), f.perm); err != nil {
			t.Fatalf("write %s: %v", f.path, err)
		}
	}
	if err := os.Symlink(outsideFile, symKey); err != nil {
		t.Fatalf("symlink symKey: %v", err)
	}
	if err := os.Symlink(validCA, symCA); err != nil {
		t.Fatalf("symlink symCA: %v", err)
	}

	t.Run("default config enables hubble autoPortForward", func(t *testing.T) {
		t.Parallel()
		cfg, err := config.Load(config.LoadOptions{ConfigDir: t.TempDir()})
		if err != nil {
			t.Fatalf("Load default failed: %v", err)
		}
		if !cfg.Remote.Hubble.AutoPortForward {
			t.Fatalf("expected Remote.Hubble.AutoPortForward=true by default")
		}
		if cfg.Remote.Hubble.InsecureSkipVerify {
			t.Fatalf("expected Remote.Hubble.InsecureSkipVerify=false by default")
		}
	})

	t.Run("valid multi-transport remote config parses cleanly", func(t *testing.T) {
		t.Parallel()
		dir := writeTempConfigFile(t, `apiVersion: kais.io/v1alpha1
remote:
  defaultDebugImage: busybox:1.36
  hubble:
    autoPortForward: true
    tls: true
    caFile: `+validCA+`
    certFile: `+validCert+`
    keyFile: `+validHubbleKey+`
    serverName: hubble-relay.kube-system.svc.cluster.local
  contexts:
    direct-ctx:
      transport: direct
    ssh-ctx:
      transport: ssh
      timeoutSeconds: 20
      ssh:
        bastion: ops@bastion.corp.internal:22
        jumpHosts:
          - ops@jump1.corp.internal:2222
        identityFile: `+validKey+`
        knownHostsFile: `+validKnownHosts+`
    socks-ctx:
      transport: socks5
      socks5:
        address: proxy.corp.internal:1080
        usernameEnv: CORP_PROXY_USER
        passwordEnv: CORP_PROXY_PASS
    iap-ctx:
      transport: gcp-iap
      gcpIAP:
        project: prod-k8s-12345
        zone: us-central1-a
        instance: gke-bastion-01
        remotePort: 8888
    ssm-ctx:
      transport: aws-ssm
      awsSSM:
        target: i-0123456789abcdef0
        remoteHost: 10.20.30.40
        remotePort: 443
        region: us-east-1
        profile: prod_sre
    ts-ctx:
      transport: tailscale
      tailscale:
        socks5Addr: "[::1]:1055"
`)
		cfg, err := config.Load(config.LoadOptions{ConfigDir: dir})
		if err != nil {
			t.Fatalf("valid remote config failed: %v", err)
		}
		if cfg.Remote.DefaultDebugImage != "busybox:1.36" {
			t.Fatalf("DefaultDebugImage = %q", cfg.Remote.DefaultDebugImage)
		}
		if len(cfg.Remote.Contexts) != 6 {
			t.Fatalf("expected 6 remote contexts, got %d", len(cfg.Remote.Contexts))
		}
		if cfg.Remote.Contexts["ssh-ctx"].TimeoutSeconds != 20 {
			t.Fatalf("ssh-ctx timeout = %d, want 20", cfg.Remote.Contexts["ssh-ctx"].TimeoutSeconds)
		}
		if cfg.Remote.Contexts["ts-ctx"].Tailscale == nil || cfg.Remote.Contexts["ts-ctx"].Tailscale.SOCKS5Addr != "[::1]:1055" {
			t.Fatalf("unexpected tailscale config: %+v", cfg.Remote.Contexts["ts-ctx"].Tailscale)
		}
	})

	invalidCases := []struct {
		name string
		yaml string
	}{
		{
			name: "inline password rejected by additionalProperties false",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: socks5\n      socks5:\n        address: 10.0.0.5:1080\n        password: secret\n",
		},
		{
			name: "gcpIAP flag injection in instance",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: gcp-iap\n      gcpIAP:\n        project: prod-k8s-12345\n        zone: us-central1-a\n        instance: --malicious-flag\n        remotePort: 8888\n",
		},
		{
			name: "gcpIAP shell metachar in zone",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: gcp-iap\n      gcpIAP:\n        project: prod-k8s-12345\n        zone: \"us-central1-a;rm -rf /\"\n        instance: bastion-1\n        remotePort: 8888\n",
		},
		{
			name: "awsSSM parameter injection comma in remoteHost",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: aws-ssm\n      awsSSM:\n        target: i-0123456789abcdef0\n        remoteHost: \"10.0.0.1,portNumber=22\"\n        remotePort: 443\n",
		},
		{
			name: "awsSSM IMDS SSRF in remoteHost",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: aws-ssm\n      awsSSM:\n        target: i-0123456789abcdef0\n        remoteHost: 169.254.169.254\n        remotePort: 80\n",
		},
		{
			name: "awsSSM unspecified 0.0.0.0 in remoteHost",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: aws-ssm\n      awsSSM:\n        target: i-0123456789abcdef0\n        remoteHost: 0.0.0.0\n        remotePort: 80\n",
		},
		{
			name: "awsSSM leading dash in profile",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: aws-ssm\n      awsSSM:\n        target: i-0123456789abcdef0\n        remoteHost: 10.0.0.1\n        remotePort: 443\n        profile: -evil\n",
		},
		{
			name: "tailscale non-loopback socks5Addr rejected",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: tailscale\n      tailscale:\n        socks5Addr: 10.20.30.40:1055\n",
		},
		{
			name: "tailscale port out of range rejected",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: tailscale\n      tailscale:\n        socks5Addr: 127.0.0.1:70000\n",
		},
		{
			name: "ssh bastion targeting cloud metadata rejected",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: ssh\n      ssh:\n        bastion: ops@169.254.169.254:22\n",
		},
		{
			name: "ssh bastion targeting unspecified :: rejected",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: ssh\n      ssh:\n        bastion: \"ops@[::]:22\"\n",
		},
		{
			name: "ssh identityFile symlink rejected",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: ssh\n      ssh:\n        bastion: ops@10.0.0.2:22\n        identityFile: " + symKey + "\n",
		},
		{
			name: "ssh identityFile group/world readable 0644 rejected",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: ssh\n      ssh:\n        bastion: ops@10.0.0.2:22\n        identityFile: " + looseKey + "\n",
		},
		{
			name: "hubble keyFile group/world readable 0644 rejected",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  hubble:\n    tls: true\n    certFile: " + validCert + "\n    keyFile: " + looseKey + "\n",
		},
		{
			name: "hubble caFile symlink rejected",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  hubble:\n    tls: true\n    caFile: " + symCA + "\n",
		},
		{
			name: "hubble unpaired certFile without keyFile rejected",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  hubble:\n    tls: true\n    certFile: " + validCert + "\n",
		},
		{
			name: "socks5 forbidden env var GEMINI_API_KEY rejected",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: socks5\n      socks5:\n        address: 10.0.0.5:1080\n        passwordEnv: GEMINI_API_KEY\n",
		},
		{
			name: "mismatched transport sub-block rejected",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: ssh\n      socks5:\n        address: 10.0.0.5:1080\n",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := writeTempConfigFile(t, tc.yaml)
			_, err := config.Load(config.LoadOptions{ConfigDir: dir})
			var vErr *config.ValidationError
			if !errors.As(err, &vErr) {
				t.Fatalf("expected *config.ValidationError for %s, got %T (%v)", tc.name, err, err)
			}
		})
	}

	airgapBlocked := []struct {
		name string
		yaml string
	}{
		{
			name: "gcp-iap blocked under airgapped",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: gcp-iap\n      gcpIAP:\n        project: prod-k8s-12345\n        zone: us-central1-a\n        instance: bastion-1\n        remotePort: 8888\n",
		},
		{
			name: "aws-ssm blocked under airgapped",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: aws-ssm\n      awsSSM:\n        target: i-0123456789abcdef0\n        remoteHost: 10.0.0.1\n        remotePort: 443\n",
		},
		{
			name: "public ssh bastion blocked under airgapped",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: ssh\n      ssh:\n        bastion: ops@bastion.example.com:22\n",
		},
		{
			name: "public socks5 proxy blocked under airgapped",
			yaml: "apiVersion: kais.io/v1alpha1\nremote:\n  contexts:\n    p:\n      transport: socks5\n      socks5:\n        address: proxy.example.com:1080\n",
		},
	}

	for _, tc := range airgapBlocked {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := writeTempConfigFile(t, tc.yaml)
			_, err := config.Load(config.LoadOptions{ConfigDir: dir, Airgapped: true})
			var agErr *config.AirgappedViolationError
			if !errors.As(err, &agErr) {
				t.Fatalf("expected *config.AirgappedViolationError for %s, got %T (%v)", tc.name, err, err)
			}
		})
	}

	t.Run("internal ssh bastion and loopback tailscale permitted under airgapped", func(t *testing.T) {
		t.Parallel()
		dir := writeTempConfigFile(t, `apiVersion: kais.io/v1alpha1
remote:
  contexts:
    int-ssh:
      transport: ssh
      ssh:
        bastion: ops@bastion.corp.internal:22
        jumpHosts:
          - ops@10.10.0.5:22
    ts-local:
      transport: tailscale
`)
		cfg, err := config.Load(config.LoadOptions{ConfigDir: dir, Airgapped: true})
		if err != nil {
			t.Fatalf("expected internal ssh & loopback tailscale allowed under airgapped, got %v", err)
		}
		if cfg.Remote.Contexts["ts-local"].Tailscale == nil || cfg.Remote.Contexts["ts-local"].Tailscale.SOCKS5Addr != config.DefaultTailscaleSOCKS5Addr {
			t.Fatalf("expected default tailscale addr %q, got %+v", config.DefaultTailscaleSOCKS5Addr, cfg.Remote.Contexts["ts-local"].Tailscale)
		}
	})
}
