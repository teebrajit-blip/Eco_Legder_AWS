const API_BASE = import.meta.env.VITE_API_URL ?? '';

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

let unauthorizedHandler: (() => void) | null = null;
export function setUnauthorizedHandler(fn: (() => void) | null) {
  unauthorizedHandler = fn;
}

async function request<T>(path: string, init?: RequestInit, suppressAuthRedirect = false): Promise<T> {
  const res = await fetch(`${API_BASE}${path}`, {
    ...init,
    credentials: 'include',
  });
  if (!res.ok) {
    let message = `HTTP ${res.status}`;
    const text = await res.text();
    if (text) {
      try {
        const parsed = JSON.parse(text);
        message = parsed.error || text;
      } catch {
        message = text;
      }
    }
    if (res.status === 401 && !suppressAuthRedirect && unauthorizedHandler) {
      unauthorizedHandler();
    }
    throw new ApiError(res.status, message);
  }
  return res.json();
}

export interface AuthUser {
  id: number;
  email: string;
}

export interface AuthResponse {
  user: AuthUser;
  expires_at: string;
}

export interface QualityFlag {
  id: number;
  meter: string;
  ts: string | null;
  kind: string;
  detail: string;
  created_at: string;
}

export interface QualityResponse {
  overall_score: number;
  daily_scores: { day: string; total: number; estimated: number; flagged: number; score: number }[];
  flags: QualityFlag[];
}

export interface SummaryResponse {
  has_run: boolean;
  run_id?: number;
  batch_count?: number;
  total_energy_kwh?: number;
  total_water_l?: number;
  total_gas_m3?: number;
  total_co2e_kg?: number;
  total_units?: number;
  avg_measured_share?: number;
  anomaly_count?: number;
  recommendation_count?: number;
}

export interface LatestRunResponse {
  exists: boolean;
  run_id?: number;
  started_at?: string;
  method_version?: string;
  range_start?: string;
  range_end?: string;
  prev_hash?: string;
  hash?: string;
  status?: string;
  conservation_passed?: boolean;
  conservation_max_diff?: number;
}

export interface BatchRow {
  id: number;
  batch_code: string;
  product_code: string;
  quantity: number;
  start_ts: string;
  end_ts: string;
  flexible: boolean;
  energy_kwh: number;
  water_l: number;
  gas_m3: number;
  co2e_kg: number;
  energy_per_unit: number;
  water_per_unit: number;
  co2e_per_unit: number;
  measured_share: number;
  anomaly_severity: string;
}

export interface ExplainResponse {
  batch: {
    id: number;
    batch_code: string;
    product_code: string;
    quantity: number;
    start_ts: string;
    end_ts: string;
  };
  totals: {
    energy_kwh: number;
    water_l: number;
    gas_m3: number;
    co2e_kg: number;
    measured_share: number;
  };
  slices_by_resource: Record<
    string,
    { machine: string; resource: string; slice_start: string; slice_end: string; amount: number; level: string }[]
  >;
  allocation_methods: Record<string, string>;
  emission_factor: {
    id: number;
    resource: string;
    scope: number;
    region: string;
    value: number;
    unit: string;
    source: string;
    version: string;
    valid_from: string;
    valid_to: string;
  } | null;
  hourly_multipliers: Record<string, number>;
  formula: string;
  run_id: number;
  run_hash: string;
}

export interface WaterfallResponse {
  has_run: boolean;
  resource: string;
  metered_total: number;
  batches_total: number;
  idle_total: number;
  overhead_total: number;
  conservation_passed: boolean;
  conservation_max_diff: number;
}

export interface TrendPoint {
  day: string;
  energy_kwh: number;
  water_l: number;
  co2e_kg: number;
  units: number;
}

export interface ProductCompareRow {
  product_code: string;
  product_name: string;
  batch_count: number;
  energy_per_unit: number;
  water_per_unit: number;
  co2e_per_unit: number;
  total_co2e_kg: number;
}

export interface AnomaliesResponse {
  anomalies: {
    id: number;
    batch_id: number;
    batch_code: string;
    product_code: string;
    metric: string;
    expected: number;
    actual: number;
    z_score: number;
    severity: string;
    explanation: {
      summary: string;
      top_factors: { factor: string; batch_value: number; baseline_value: number; percent_diff: number }[];
    };
  }[];
  idle_by_machine: { machine: string; idle_kwh: number; total_kwh: number; idle_share: number }[];
  scatter?: {
    batch_id: number;
    batch_code: string;
    product_code: string;
    expected_energy: number;
    actual_energy: number;
    is_anomaly: boolean;
  }[];
}

export interface RecommendationRow {
  id: number;
  batch_id: number;
  batch_code: string;
  product_code: string;
  window_start: string;
  window_end: string;
  current_start: string;
  current_end: string;
  suggested_start: string;
  energy_kwh: number;
  saving_co2e_kg: number;
  saving_low: number;
  saving_high: number;
  note: string;
}

export interface WhatIfResponse {
  batch_id: number;
  current_start: string;
  proposed_start: string;
  current_co2e_kg: number;
  proposed_co2e_kg: number;
  saving_co2e_kg: number;
  saving_pct: number;
  conflict: boolean;
  outside_window: boolean;
}

export interface AdvisorResponse {
  answer: string;
  source: string;
  model?: string;
  region?: string;
  notice?: string;
  run_id?: number;
}

export interface ProductRow {
  id: number;
  code: string;
  name: string;
  unit: string;
}

export const api = {
  me: () => request<AuthResponse>('/api/auth/me', undefined, true),
  login: (email: string, password: string) =>
    request<AuthResponse>(
      '/api/auth/login',
      {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ email, password }),
      },
      true
    ),
  register: (email: string, password: string) =>
    request<AuthResponse>(
      '/api/auth/register',
      {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ email, password }),
      },
      true
    ),
  logout: () => request<{ status: string }>('/api/auth/logout', { method: 'POST' }, true),
  uploadBatches: (file: File) => {
    const fd = new FormData();
    fd.append('file', file);
    return request<{ parsed_rows: number; batches_upserted: number; rejected_rows: number; flags_created: number }>('/api/ingest/batches', {
      method: 'POST',
      body: fd,
    });
  },
  uploadReadings: (file: File) => {
    const fd = new FormData();
    fd.append('file', file);
    return request<{ parsed_rows: number; readings_upserted: number; rejected_rows: number; flags_created: number }>('/api/ingest/readings', {
      method: 'POST',
      body: fd,
    });
  },
  getQuality: () => request<QualityResponse>('/api/quality'),
  runCalculation: () =>
    request<{ run_id: number; hash: string; conservation: { passed: boolean; max_diff: number }; batches_computed: number; anomalies_found: number; recommendations: number }>(
      '/api/runs',
      { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' }
    ),
  getLatestRun: () => request<LatestRunResponse>('/api/runs/latest'),
  getSummary: () => request<SummaryResponse>('/api/summary'),
  getBatches: (params?: { product?: string; anomalous?: boolean }) => {
    const qs = new URLSearchParams();
    if (params?.product) qs.set('product', params.product);
    if (params?.anomalous) qs.set('anomalous', 'true');
    const q = qs.toString();
    return request<BatchRow[]>(`/api/batches${q ? `?${q}` : ''}`);
  },
  explainBatch: (id: number) => request<ExplainResponse>(`/api/batches/${id}/explain`),
  getWaterfall: (resource = 'electricity') => request<WaterfallResponse>(`/api/waterfall?resource=${resource}`),
  getTrends: () => request<TrendPoint[]>('/api/trends'),
  getProductsCompare: () => request<ProductCompareRow[]>('/api/products/compare'),
  getAnomalies: () => request<AnomaliesResponse>('/api/anomalies'),
  getRecommendations: () => request<RecommendationRow[]>('/api/recommendations'),
  whatIf: (batch_id: number, start: string) =>
    request<WhatIfResponse>('/api/whatif', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ batch_id, start }),
    }),
  askAdvisor: (question: string) =>
    request<AdvisorResponse>('/api/advisor', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ question }),
    }),
  getProducts: () => request<ProductRow[]>('/api/products'),
  getFactors: () =>
    request<{
      emission_factors: { id: number; resource: string; scope: number; region: string; value: number; unit: string; source: string; version: string }[];
      grid_intensity_profile: Record<string, number>;
      profile_note: string;
    }>('/api/factors'),
  batchReportCsvUrl: (id: number) => `${API_BASE}/api/reports/batch/${id}.csv`,
  summaryReportCsvUrl: () => `${API_BASE}/api/reports/summary.csv`,
  downloadCsv: async (url: string, filename: string) => {
    const res = await fetch(url, { credentials: 'include' });
    if (!res.ok) {
      if (res.status === 401 && unauthorizedHandler) {
        unauthorizedHandler();
      }
      throw new ApiError(res.status, `Download failed (HTTP ${res.status})`);
    }
    const blob = await res.blob();
    const objUrl = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = objUrl;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(objUrl);
  },
};
