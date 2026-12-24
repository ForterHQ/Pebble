export interface LoginMethod {
  key: string;
  enabled: boolean;
  ready: boolean;
  config: Record<string, Object>;
}

export interface AuthCapabilities {
  methods: LoginMethod[];
  registration_enabled: boolean;
  product_name: string;
  mode: string;
}

export interface VerificationChallenge {
  challenge_id: string;
  expires_at: number;
  retry_after: number;
  locale?: string;
}

export interface BoundIdentity {
  id: string;
  provider: string;
  subject: string;
  verified_at?: number;
}

export interface AuthDevice {
  id: string;
  platform: string;
  name?: string;
  model: string;
  os_version: string;
  app_version: string;
  app_build: string;
  first_seen_at: number;
  last_seen_at: number;
  last_ip: string;
  user_agent: string;
  session_count: number;
}

export interface DeviceSession {
  id: string;
  device_id: string;
  created_at: number;
  last_seen_at: number;
  refreshed_at: number;
  revoked_at?: number;
}

export interface OAuthChallenge {
  challenge_id: string;
  provider: string;
  nonce: string;
  state: string;
  authorization_url: string;
  redirect_uri: string;
  client_id: string;
}
