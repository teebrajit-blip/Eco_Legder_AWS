import React, { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { CalendarClock, ArrowRight } from 'lucide-react';
import { api, RecommendationRow } from '../api/client';
import { WhatIfPanel } from '../components/WhatIfPanel';

export const Recommendations: React.FC = () => {
  const { data: recsData, isLoading } = useQuery({ queryKey: ['recommendations'], queryFn: api.getRecommendations });
  const { data: factors } = useQuery({ queryKey: ['factors'], queryFn: api.getFactors });
  const [selected, setSelected] = useState<RecommendationRow | null>(null);
  const recs = recsData ?? [];

  const activeRec = selected || recs[0] || null;

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h1 className="text-2xl font-bold text-slate-900">Low-Carbon Schedule Recommendations</h1>
          <p className="text-sm text-slate-500">
            Recommendation-only engine for flexible batches (≥ 2% carbon saving). Never controls machines directly.
          </p>
        </div>
        {factors?.profile_note && (
          <span className="rounded-lg border border-amber-200 bg-amber-50 px-3 py-1.5 text-xs text-amber-800">
            {factors.profile_note}
          </span>
        )}
      </div>

      <div className="grid grid-cols-1 gap-6 lg:grid-cols-5">
        <div className="lg:col-span-3 overflow-x-auto rounded-xl border border-slate-200 bg-white shadow-sm">
          <table className="min-w-full divide-y divide-slate-200 text-sm">
            <thead className="bg-slate-50 text-left text-xs font-semibold uppercase text-slate-500">
              <tr>
                <th className="px-4 py-3">Batch</th>
                <th className="px-4 py-3">Shift Window (UTC)</th>
                <th className="px-4 py-3 text-right">Saving (kgCO₂e)</th>
                <th className="px-4 py-3 text-right">±10% Range</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-100">
              {isLoading && (
                <tr><td colSpan={4} className="px-4 py-6 text-center text-slate-500">Loading recommendations...</td></tr>
              )}
              {recs.map((r) => (
                <tr
                  key={r.id}
                  onClick={() => setSelected(r)}
                  className={`cursor-pointer hover:bg-emerald-50/40 ${activeRec?.id === r.id ? 'bg-emerald-50' : ''}`}
                >
                  <td className="px-4 py-3">
                    <div className="font-mono font-semibold text-slate-900">{r.batch_code}</div>
                    <div className="text-xs text-slate-500">{r.product_code}</div>
                  </td>
                  <td className="px-4 py-3 text-xs font-mono text-slate-700">
                    <span className="inline-flex items-center gap-1.5">
                      <CalendarClock className="h-3.5 w-3.5 text-slate-400" />
                      {new Date(r.current_start).toISOString().slice(11, 16)}
                      <ArrowRight className="h-3 w-3 text-emerald-600" />
                      <span className="font-bold text-emerald-700">{new Date(r.suggested_start).toISOString().slice(11, 16)}</span>
                    </span>
                  </td>
                  <td className="px-4 py-3 text-right font-bold text-emerald-700">-{r.saving_co2e_kg.toFixed(2)}</td>
                  <td className="px-4 py-3 text-right text-xs text-slate-500">
                    {r.saving_low.toFixed(2)} – {r.saving_high.toFixed(2)}
                  </td>
                </tr>
              ))}
              {!isLoading && recs.length === 0 && (
                <tr><td colSpan={4} className="px-4 py-8 text-center text-slate-500">No shift recommendations ≥ 2% found.</td></tr>
              )}
            </tbody>
          </table>
        </div>

        <div className="lg:col-span-2">
          <WhatIfPanel recommendation={activeRec} />
        </div>
      </div>
    </div>
  );
};
