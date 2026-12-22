import React, { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Download, Printer } from 'lucide-react';
import { api } from '../api/client';

export const Reports: React.FC = () => {
  const [exportError, setExportError] = useState<string | null>(null);
  const summary = useQuery({ queryKey: ['summary'], queryFn: api.getSummary });
  const latestRun = useQuery({ queryKey: ['latestRun'], queryFn: api.getLatestRun });
  const batches = useQuery({ queryKey: ['batches'], queryFn: () => api.getBatches() });
  const factors = useQuery({ queryKey: ['factors'], queryFn: api.getFactors });

  const s = summary.data;

  return (
    <div className="space-y-6">
      <div className="no-print flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold text-slate-900">Exportable Footprint Reports</h1>
          <p className="text-sm text-slate-500">Download full CSV ledgers or print/save a clean audit-ready PDF.</p>
        </div>
        <div className="flex items-center gap-2">
          <button
            onClick={async () => {
              setExportError(null);
              try {
                await api.downloadCsv(api.summaryReportCsvUrl(), 'ecoledger_summary.csv');
              } catch (err) {
                setExportError((err as Error).message || 'Export failed');
              }
            }}
            className="inline-flex items-center gap-2 rounded-lg border border-slate-300 bg-white px-4 py-2 text-sm font-medium text-slate-700 hover:bg-slate-50"
          >
            <Download className="h-4 w-4" /> Export Period CSV
          </button>
          <button
            onClick={() => window.print()}
            className="inline-flex items-center gap-2 rounded-lg bg-emerald-600 px-4 py-2 text-sm font-medium text-white hover:bg-emerald-700"
          >
            <Printer className="h-4 w-4" /> Print / Save as PDF
          </button>
        </div>
      </div>

      {exportError && (
        <div className="no-print rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700">{exportError}</div>
      )}

      <div className="print-card rounded-xl border border-slate-200 bg-white p-6 shadow-sm">
        <div className="border-b border-slate-200 pb-4">
          <h2 className="text-xl font-bold text-slate-900">EcoLedger Batch Sustainability Statement</h2>
          <p className="text-xs text-slate-500">
            Run #{latestRun.data?.run_id ?? '—'} · Method {latestRun.data?.method_version ?? '—'} · Conservation:{' '}
            {latestRun.data?.conservation_passed ? 'PASSED' : 'FAILED'} · Hash: {latestRun.data?.hash?.slice(0, 16) ?? '—'}
          </p>
        </div>

        <div className="my-4 grid grid-cols-4 gap-4 text-sm">
          <div><div className="text-xs text-slate-500">Total Batches</div><div className="font-bold">{s?.batch_count ?? 0}</div></div>
          <div><div className="text-xs text-slate-500">Total Energy</div><div className="font-bold">{(s?.total_energy_kwh ?? 0).toFixed(1)} kWh</div></div>
          <div><div className="text-xs text-slate-500">Total Water</div><div className="font-bold">{(s?.total_water_l ?? 0).toFixed(1)} L</div></div>
          <div><div className="text-xs text-slate-500">Total Carbon</div><div className="font-bold text-emerald-700">{(s?.total_co2e_kg ?? 0).toFixed(2)} kgCO₂e</div></div>
        </div>

        <div className="my-4 rounded-lg bg-slate-50 p-3 text-xs text-slate-600">
          <div className="font-semibold text-slate-800">Emission Factors & Methodology</div>
          {(factors.data?.emission_factors || []).map((f) => (
            <div key={f.id}>
              • {f.resource} ({f.region}): {f.value} {f.unit} — {f.source} ({f.version})
            </div>
          ))}
          <div className="mt-1 italic">Water has no carbon term in v1 (scope choice).</div>
        </div>

        <table className="min-w-full divide-y divide-slate-200 text-xs">
          <thead className="bg-slate-50 text-left font-semibold uppercase text-slate-500">
            <tr>
              <th className="px-3 py-2">Batch</th>
              <th className="px-3 py-2">Product</th>
              <th className="px-3 py-2 text-right">Qty</th>
              <th className="px-3 py-2 text-right">Energy (kWh)</th>
              <th className="px-3 py-2 text-right">Water (L)</th>
              <th className="px-3 py-2 text-right">CO₂e (kg)</th>
              <th className="px-3 py-2 text-right">CO₂e/unit</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-100">
            {(batches.data || []).map((b) => (
              <tr key={b.id}>
                <td className="px-3 py-1.5 font-mono font-semibold">{b.batch_code}</td>
                <td className="px-3 py-1.5">{b.product_code}</td>
                <td className="px-3 py-1.5 text-right">{b.quantity.toFixed(0)}</td>
                <td className="px-3 py-1.5 text-right">{b.energy_kwh.toFixed(2)}</td>
                <td className="px-3 py-1.5 text-right">{b.water_l.toFixed(1)}</td>
                <td className="px-3 py-1.5 text-right font-semibold">{b.co2e_kg.toFixed(2)}</td>
                <td className="px-3 py-1.5 text-right">{b.co2e_per_unit.toFixed(4)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
};
