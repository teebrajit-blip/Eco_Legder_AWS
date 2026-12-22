import React, { useState, useEffect } from 'react';
import { useMutation } from '@tanstack/react-query';
import { api, RecommendationRow, WhatIfResponse } from '../api/client';
import { Sliders, AlertTriangle } from 'lucide-react';

interface WhatIfPanelProps {
  recommendation: RecommendationRow | null;
}

export const WhatIfPanel: React.FC<WhatIfPanelProps> = ({ recommendation }) => {
  const [offsetSteps, setOffsetSteps] = useState(0);
  const [result, setResult] = useState<WhatIfResponse | null>(null);

  const mutation = useMutation({
    mutationFn: ({ batchId, start }: { batchId: number; start: string }) => api.whatIf(batchId, start),
    onSuccess: (data) => setResult(data),
  });

  useEffect(() => {
    setOffsetSteps(0);
    setResult(null);
    if (recommendation) {
      mutation.mutate({ batchId: recommendation.batch_id, start: recommendation.suggested_start });
    }
  }, [recommendation?.batch_id]);

  if (!recommendation) {
    return (
      <div className="rounded-xl border border-slate-200 bg-white p-5 text-sm text-slate-500">
        Select a recommendation to explore start-time shifts with the What-If slider.
      </div>
    );
  }

  const winStart = new Date(recommendation.window_start).getTime();
  const winEnd = new Date(recommendation.window_end).getTime();
  const curStart = new Date(recommendation.current_start).getTime();
  const curEnd = new Date(recommendation.current_end).getTime();
  const durationMs = Math.max(0, curEnd - curStart);
  const maxSteps = Math.max(0, Math.floor((winEnd - winStart - durationMs) / (30 * 60 * 1000)));
  const proposedMs = winStart + offsetSteps * 30 * 60 * 1000;
  const proposedISO = new Date(proposedMs).toISOString();

  const handleSlider = (steps: number) => {
    setOffsetSteps(steps);
    const iso = new Date(winStart + steps * 30 * 60 * 1000).toISOString();
    mutation.mutate({ batchId: recommendation.batch_id, start: iso });
  };

  return (
    <div className="rounded-xl border border-slate-200 bg-white p-5 shadow-sm">
      <div className="mb-3 flex items-center gap-2">
        <Sliders className="h-4 w-4 text-emerald-600" />
        <h3 className="text-base font-semibold text-slate-900">
          What-If Shift Simulator — {recommendation.batch_code}
        </h3>
      </div>
      <p className="mb-4 text-xs text-slate-500">
        Slide across the allowed window ({new Date(winStart).toISOString().slice(11, 16)}–{new Date(winEnd).toISOString().slice(11, 16)} UTC). Current start: {new Date(curStart).toISOString().slice(11, 16)} UTC.
      </p>

      <input
        type="range"
        min={0}
        max={maxSteps}
        value={offsetSteps}
        onChange={(e) => handleSlider(Number(e.target.value))}
        className="w-full accent-emerald-600"
      />
      <div className="mt-1 flex justify-between text-xs text-slate-500">
        <span>Window Start</span>
        <span className="font-mono font-semibold text-slate-800">Proposed: {proposedISO.slice(11, 16)} UTC</span>
        <span>Window End</span>
      </div>

      {result && (
        <div className="mt-4 grid grid-cols-3 gap-3 text-center text-xs">
          <div className="rounded-lg bg-slate-50 p-3">
            <div className="text-slate-500">Current CO₂e</div>
            <div className="mt-1 text-lg font-bold text-slate-900">{result.current_co2e_kg.toFixed(2)} kg</div>
          </div>
          <div className="rounded-lg bg-slate-50 p-3">
            <div className="text-slate-500">Proposed CO₂e</div>
            <div className="mt-1 text-lg font-bold text-sky-700">{result.proposed_co2e_kg.toFixed(2)} kg</div>
          </div>
          <div className={`rounded-lg p-3 ${result.saving_co2e_kg >= 0 ? 'bg-emerald-50' : 'bg-rose-50'}`}>
            <div className="text-slate-500">Net Saving</div>
            <div className={`mt-1 text-lg font-bold ${result.saving_co2e_kg >= 0 ? 'text-emerald-700' : 'text-rose-700'}`}>
              {result.saving_co2e_kg >= 0 ? '-' : '+'}{Math.abs(result.saving_co2e_kg).toFixed(2)} kg ({result.saving_pct.toFixed(1)}%)
            </div>
          </div>
        </div>
      )}

      {result?.conflict && (
        <div className="mt-3 flex items-center gap-2 rounded-lg border border-amber-200 bg-amber-50 p-2.5 text-xs text-amber-800">
          <AlertTriangle className="h-4 w-4 shrink-0" />
          Machine is already booked at this proposed start time.
        </div>
      )}

      {result?.outside_window && (
        <div className="mt-3 flex items-center gap-2 rounded-lg border border-rose-200 bg-rose-50 p-2.5 text-xs text-rose-800">
          <AlertTriangle className="h-4 w-4 shrink-0" />
          Proposed start is outside the batch's allowed scheduling window.
        </div>
      )}
    </div>
  );
};
