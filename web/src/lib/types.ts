// The admin API's JSON, as the Go handlers write it (internal/gateway/admin.go,
// adminconfig.go and tailnet.go). Field names are the Go json tags, so they stay snake_case.

export interface GatewayKey {
  id: string;
  name: string;
  models: string[] | null;
  rpm?: number;
  tpm?: number;
  budget_usd_month?: number;
  /** Stores this key's request and response bodies (ADR-0028). */
  log_bodies: boolean;
  created_at: string;
  revoked_at?: string;
  spend_usd_month: number;
  inflight: number;
}

/** POST /api/keys: the secret is in `key`, shown once. */
export interface CreatedKey {
  key: string;
  record: GatewayKey;
}

export interface UsageRow {
  group: string;
  requests: number;
  errors: number;
  input_tokens: number;
  output_tokens: number;
  cost_usd: number;
  avg_ttft_ms: number;
}

export interface RequestRow {
  id: string;
  ts: string;
  key_id: string;
  /** The X-App-Name header the client sent, cleaned; empty when none. */
  app: string;
  /** The tailnet machine of a keyless call ("laptop (you@example.com)"); empty otherwise. */
  client: string;
  /** unified | passthrough | admin_test (playground on rows from before the rewrite) */
  mode: string;
  route: string;
  provider: string;
  upstream_model: string;
  /** The path the client called, such as /v1/chat/completions. */
  path: string;
  stream: boolean;
  status: number;
  attempts: number;
  ttft_ms: number | null;
  total_ms: number;
  input_tokens: number;
  output_tokens: number;
  cached_tokens: number;
  cache_write_tokens: number;
  reasoning_tokens: number;
  /** The counts were estimated from bytes: the provider reported none. */
  usage_estimated: boolean;
  cost_usd: number;
  /** config | provider | models.dev | none | plan; empty for old rows and rows with no tokens. */
  price_source: string;
  error_type: string;
  error_message: string;
  client_cancelled: boolean;
  stream_truncated: boolean;
  /** Bodies are stored for this request: GET /api/requests/{id}/body. */
  has_body?: boolean;
}

/** GET /api/requests/{id}/body (ADR-0028). */
export interface RequestBody {
  request_id: string;
  ts: string;
  key_id: string;
  /** What the client sent. */
  request: string;
  /** What the gateway sent back: JSON, or the stream's server-sent events. */
  response: string;
  request_truncated: boolean;
  response_truncated: boolean;
}

export interface ProviderKey {
  label: string;
  weight?: number;
}

/** One key line sent when saving a provider: exactly one source, or `keep`. */
export interface ProviderKeyInput {
  paste?: string;
  env?: string;
  file?: string;
  keep?: number;
  weight?: number;
}

export interface Provider {
  name: string;
  kind: string;
  base_url: string;
  allow_private: boolean;
  keys: ProviderKey[];
  quirks: Record<string, unknown>;
  timeouts: Record<string, unknown>;
  source: "environment" | "saved";
  used_by: string[];
  /** Why the gateway cannot use this provider (a missing or undecryptable key); absent when fine. */
  problem?: string;
}

export interface Price {
  input_per_mtok: number;
  output_per_mtok: number;
  cached_input_per_mtok?: number;
  cache_write_per_mtok?: number;
}

/** A model a provider offers (GET /api/config/providers/{name}/models). */
export interface AvailableModel {
  id: string;
  /** The models.dev list price, when known. */
  price?: Price;
}

export interface WorkerModel {
  id: string;
  name?: string;
}

export interface WorkerLimits {
  concurrency?: number;
}

export interface WorkerCapabilities {
  system_prompt_append?: boolean;
  turn_usage?: boolean;
  modes?: boolean;
  config_options?: boolean;
  [extra: string]: unknown;
}

/** A worker as the registry saw it, connected or recently offline. */
export interface WorkerInfo {
  id: string;
  token_id: string;
  name: string;
  version?: string;
  workspace?: string;
  agent?: string;
  agent_version?: string;
  tier?: string;
  models: WorkerModel[];
  limits: WorkerLimits;
  capabilities: WorkerCapabilities;
  connected: boolean;
  active: number;
  connected_at?: string;
  last_seen: string;
}

/** One worker token; only its id and name are shown after creation. */
export interface WorkerToken {
  id: string;
  name: string;
  created_at: string;
  revoked_at?: string;
}

/** POST /api/workers/tokens: the secret is in `token`, shown once. */
export interface CreatedWorkerToken {
  token: string;
  record: WorkerToken;
  note: string;
}

export interface ProviderModels {
  /** "provider": the provider's own list; "catalog": models.dev's, because asking failed. */
  source: "provider" | "catalog";
  /** Why the provider could not be asked, when source is "catalog". */
  error: string;
  models: AvailableModel[];
}

export interface Model {
  name: string;
  provider: string;
  upstream_model?: string;
  price: Price;
  caps: Record<string, unknown>;
  timeouts: Record<string, unknown>;
  used_by?: string[];
  [extra: string]: unknown;
}

export interface Route {
  deployments: { model: string; weight?: number }[];
  retry: { max_attempts?: number; [extra: string]: unknown };
  fallback?: string[];
  fallback_on?: string[];
}

export interface RouteEntry {
  name: string;
  route: Route;
  used_by: string[];
}

export interface Unpriced {
  provider: string;
  upstream_model: string;
  requests: number;
  input_tokens: number;
  output_tokens: number;
  last_seen: string;
  model?: string;
}

export interface Settings {
  auto_providers?: boolean;
  /** Built-in providers the operator turned off: they stay off even with their key variable set. */
  disabled_providers?: string[];
  passthrough?: Record<string, string>;
  defaults: {
    key_limits: { rpm?: number; tpm?: number; concurrency?: number; max_body_bytes?: number };
    request_retention_days?: number;
    body_retention_days?: number;
    [extra: string]: unknown;
  };
  tailnet?: TailnetSettings;
}

/** Settings > Tailnet, as saved (ADR-0044, ADR-0045, ADR-0053). */
export interface TailnetSettings {
  enabled: boolean;
  keyless: boolean;
  /** Outbound Tailscale exit-node selector: "", "auto", hostname, MagicDNS name, IP, or StableNodeID. */
  exit_node?: string;
  allow: string[] | null;
  deny: string[] | null;
  models: string[] | null;
  rpm?: number;
  tpm?: number;
  concurrency?: number;
  budget_usd_month?: number;
  /** Store keyless calls' request and response bodies, like a key's log_bodies. */
  log_bodies: boolean;
}

/** An advertised exit node discovered on the tailnet (ExitNodeOption == true). */
export interface ExitNodePeer {
  id: string;
  hostname: string;
  dns_name?: string;
  ips?: string[];
  online: boolean;
  active?: boolean;
}

/** Live outbound exit-node routing state (ADR-0053). */
export interface ExitNodeStatus {
  configured: string;
  status: "disabled" | "connected" | "fallback_direct";
  active_path: "exit_node" | "direct";
  reason?: string;
  active_node?: ExitNodePeer;
  available?: ExitNodePeer[];
}

/** The tailnet node's live state. */
export interface TailnetStatus {
  state: "off" | "starting" | "needs_login" | "running" | "error";
  hostname: string;
  name?: string;
  tailnet?: string;
  magic_dns_suffix?: string;
  ips?: string[];
  login_url?: string;
  https: boolean;
  error?: string;
}

/** GET /api/tailnet. */
export interface TailnetView {
  /** This gateway has a tailnet node (always, outside tests). */
  available: boolean;
  /** Turned on by TINY_AIGW_TAILSCALE or -tailscale: the switch cannot turn it off. */
  forced: boolean;
  /** Overridden by TINY_AIGW_TAILSCALE_EXIT_NODE or --tailscale-exit-node. */
  exit_node_forced?: boolean;
  status?: TailnetStatus;
  exit_node?: ExitNodeStatus;
  spend_usd_month: number;
  inflight: number;
}

export interface CatalogEntry {
  name: string;
  kind: string;
  base_url: string;
  env: string;
}

/** GET /api/config/all: the editable configuration. */
export interface ConfigAll {
  version: number;
  updated_at?: string;
  imported_from?: string;
  providers: Provider[];
  models: Model[];
  routes: RouteEntry[];
  settings: Settings;
  unpriced: Unpriced[];
  /** Names apps sent in the last 30 days, most used first, ready to send again. */
  used_models: string[];
  /** Per enabled provider, the model names the pricing catalog knows. */
  provider_models: Record<string, string[]>;
  catalog: CatalogEntry[];
  provider_kinds: string[];
  fallback_classes: string[];
}

/** A deployment's or provider key's health (ADR-0043): "open" while paused after failures. */
export interface Health {
  state: "closed" | "open";
  consecutive_failures: number;
  open_until?: string;
  cooldown_until?: string;
  requests: number;
  errors: number;
}

/** GET /api/config: what the running gateway uses. */
export interface Status {
  version: string;
  loaded_at: string;
  providers: { Name: string; Kind: string; BaseURL: string; Keys: number }[];
  /** By deployment ("sonnet#0": model sonnet on its provider's first key) and provider key ("anthropic#0"). */
  health: Record<string, Health>;
  usage_queue: { queued: number; dropped: number; written: number };
}

export interface TestResult {
  ok: boolean;
  status: number;
  ms: number;
  error?: string;
  output_tokens?: number;
  cost_usd?: number;
  price_source?: string; // provider, config, models.dev, plan or none (ADR-0027)
}
