import React, { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Zap, Droplets, Factory, ShieldCheck, AlertTriangle, Package } from 'lucide-react';
import { api } from '../api/client';
import { KpiCard } from '../components/KpiCard';
import { Waterfall } from '../components/Waterfall';
import { TrendChart } from '../components/TrendChart';

export const Dashboard: React.FC = () => {
  const [wfResource, setWfResource] = useState('electricity');

  const summary = useQuery({ queryKey: ['summary'], queryFn: api.getSummary });
  const quality = useQuery({ queryKey: ['quality'], queryFn: api.getQuality });
  const latestRun = useQuery({ queryKey: ['latestRun'], queryFn: api.getLatestRun });
  const waterfall = useQuery({ queryKey: ['waterfall', wfResource], queryFn: () => api.getWaterfall(wfResource) });
  const trends = useQuery({ queryKey: ['trends'], queryFn: api.getTrends });
  const anomalies = useQuery({ queryKey: ['anomalies'], queryFn: api.getAnomalies });

  const s = summary.data;
  const qScore = quality.data?.overall_score ?? 1;

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h1 className="text-2xl font-bold text-slate-900">Factory Sustainability Dashboard</h1>
          <p className="text-sm text-slate-500">
            Batch-level energy, water, and carbon accounting with full conservation & audit traceability
          </p>
        </div>
        {latestRun.data?.exists && (
          <div
            className={`flex items-center gap-2 rounded-lg border px-3 py-1.5 text-xs shadow-sm ${
              latestRun.data.status === 'failed'
                ? 'border-rose-200 bg-rose-50 text-rose-700'
                : 'border-slate-200 bg-white text-slate-600'
            }`}
          >
            <ShieldCheck className={`h-4 w-4 ${latestRun.data.status === 'failed' ? 'text-rose-600' : 'text-emerald-600'}`} />
            <span>
              Run #{latestRun.data.run_id}
              {latestRun.data.status === 'failed' ? ' failed' : ''}
            </span>
            <span className="font-mono text-slate-400">{latestRun.data.hash?.slice(0, 12)}...</span>
          </div>
        )}
      </div>

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-5">
        <KpiCard
          title="Total Carbon"
          value={s?.has_run ? `${(s.total_co2e_kg ?? 0).toFixed(1)} kg` : '—'}
          subtitle="Scope 1 (gas) + Scope 2 (grid)"
          accent="emerald"
          icon={<Factory className="h-4 w-4" />}
        />
        <KpiCard
          title="Total Energy"
          value={s?.has_run ? `${(s.total_energy_kwh ?? 0).toFixed(1)} kWh` : '—'}
          subtitle={s?.has_run ? `${((s.avg_measured_share ?? 0) * 100).toFixed(0)}% directly measured` : 'No run yet'}
          accent="sky"
          icon={<Zap className="h-4 w-4" />}
        />
        <KpiCard
          title="Total Water"
          value={s?.has_run ? `${(s.total_water_l ?? 0).toFixed(0)} L` : '—'}
          subtitle="No carbon term in v1 (scope)"
          accent="sky"
          icon={<Droplets className="h-4 w-4" />}
        />
        <KpiCard
          title="Units Produced"
          value={s?.has_run ? `${(s.total_units ?? 0).toLocaleString()}` : '—'}
          subtitle={s?.has_run ? `Across ${s.batch_count} batches` : 'Upload CSVs to start'}
          accent="slate"
          icon={<Package className="h-4 w-4" />}
        />
        <KpiCard
          title="Data Quality Score"
          value={`${(qScore * 100).toFixed(1)}%`}
          subtitle={`${quality.data?.flags?.length ?? 0} quality flags logged`}
          accent={qScore >= 0.95 ? 'emerald' : 'amber'}
          icon={<AlertTriangle className="h-4 w-4" />}
        />
      </div>

      <div className="grid grid-cols-1 gap-6 lg:grid-cols-2">
        <Waterfall data={waterfall.data} resource={wfResource} onResourceChange={setWfResource} />
        <TrendChart data={trends.data || []} metric="co2e_kg" title="Daily Carbon Footprint (kgCO₂e)" />
      </div>

      <div className="rounded-xl border border-slate-200 bg-white p-5 shadow-sm">
        <h3 className="mb-3 text-base font-semibold text-slate-900">Recent Anomaly Alerts</h3>
        {anomalies.data?.anomalies && anomalies.data.anomalies.length > 0 ? (
          <div className="divide-y divide-slate-100">
            {anomalies.data.anomalies.slice(0, 5).map((a) => (
              <div key={a.id} className="flex flex-wrap items-center justify-between gap-2 py-2.5 text-sm">
                <div>
                  <span className="font-mono font-semibold text-slate-900">{a.batch_code}</span>{' '}
                  <span className="text-slate-500">({a.product_code} · {a.metric})</span>
                  <p className="text-xs text-slate-600">{a.explanation?.summary}</p>
                </div>
                <span
                  className={`rounded-full px-2.5 py-0.5 text-xs font-semibold ${
                    a.severity === 'high' ? 'bg-rose-100 text-rose-800' : 'bg-amber-100 text-amber-800'
                  }`}
                >
                  {a.severity} (z={a.z_score.toFixed(2)})
                </span>
              </div>
            ))}
          </div>
        ) : (
          <p className="text-sm text-slate-500">No anomalies flagged in the latest calculation run.</p>
        )}
      </div>
    </div>
  );
};
