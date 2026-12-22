import React, { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { UploadCloud, CheckCircle2, AlertTriangle } from 'lucide-react';
import { api } from '../api/client';

export const Upload: React.FC = () => {
  const qc = useQueryClient();
  const [batchResult, setBatchResult] = useState<string | null>(null);
  const [readingResult, setReadingResult] = useState<string | null>(null);

  const quality = useQuery({ queryKey: ['quality'], queryFn: api.getQuality });

  const uploadBatches = useMutation({
    mutationFn: api.uploadBatches,
    onSuccess: (res) => {
      setBatchResult(`Parsed ${res.parsed_rows} rows → Upserted ${res.batches_upserted} batches (${res.rejected_rows} rejected, ${res.flags_created} flags)`);
      qc.invalidateQueries({ queryKey: ['quality'] });
    },
  });

  const uploadReadings = useMutation({
    mutationFn: api.uploadReadings,
    onSuccess: (res) => {
      setReadingResult(`Parsed ${res.parsed_rows} rows → Upserted ${res.readings_upserted} readings (${res.rejected_rows} rejected, ${res.flags_created} flags)`);
      qc.invalidateQueries({ queryKey: ['quality'] });
    },
  });

  return (
    <div className="space-y-6">
      <div>
        <h1 className="text-2xl font-bold text-slate-900">Data Ingestion & Validation</h1>
        <p className="text-sm text-slate-500">
          Upload <code className="rounded bg-slate-100 px-1">batches.csv</code> and <code className="rounded bg-slate-100 px-1">readings.csv</code>. Re-uploads upsert rows without duplicating identical quality flags; issues are logged to <code className="rounded bg-slate-100 px-1">data_quality_flags</code>.
        </p>
      </div>

      <div className="grid grid-cols-1 gap-6 md:grid-cols-2">
        <label className="flex cursor-pointer flex-col items-center justify-center rounded-xl border-2 border-dashed border-slate-300 bg-white p-8 text-center transition hover:border-emerald-500 hover:bg-emerald-50/30">
          <UploadCloud className="mb-3 h-10 w-10 text-emerald-600" />
          <span className="text-base font-semibold text-slate-900">Upload batches.csv</span>
          <span className="mt-1 text-xs text-slate-500">batch_code, product_code, machine_code, start, end, quantity, flexible...</span>
          <input
            type="file"
            accept=".csv"
            className="hidden"
            onChange={(e) => {
              const f = e.target.files?.[0];
              if (f) uploadBatches.mutate(f);
              e.target.value = '';
            }}
          />
          {uploadBatches.isPending && <span className="mt-3 text-xs font-medium text-emerald-700">Uploading & validating...</span>}
          {batchResult && (
            <div className="mt-3 flex items-center gap-1.5 rounded-lg bg-emerald-50 px-3 py-1.5 text-xs font-medium text-emerald-800">
              <CheckCircle2 className="h-4 w-4" /> {batchResult}
            </div>
          )}
          {uploadBatches.error && (
            <div className="mt-3 text-xs text-rose-600">{(uploadBatches.error as Error).message}</div>
          )}
        </label>

        <label className="flex cursor-pointer flex-col items-center justify-center rounded-xl border-2 border-dashed border-slate-300 bg-white p-8 text-center transition hover:border-sky-500 hover:bg-sky-50/30">
          <UploadCloud className="mb-3 h-10 w-10 text-sky-600" />
          <span className="text-base font-semibold text-slate-900">Upload readings.csv</span>
          <span className="mt-1 text-xs text-slate-500">ts, machine_code, resource, value, unit (15-min intervals)</span>
          <input
            type="file"
            accept=".csv"
            className="hidden"
            onChange={(e) => {
              const f = e.target.files?.[0];
              if (f) uploadReadings.mutate(f);
              e.target.value = '';
            }}
          />
          {uploadReadings.isPending && <span className="mt-3 text-xs font-medium text-sky-700">Uploading & validating...</span>}
          {readingResult && (
            <div className="mt-3 flex items-center gap-1.5 rounded-lg bg-sky-50 px-3 py-1.5 text-xs font-medium text-sky-800">
              <CheckCircle2 className="h-4 w-4" /> {readingResult}
            </div>
          )}
          {uploadReadings.error && (
            <div className="mt-3 text-xs text-rose-600">{(uploadReadings.error as Error).message}</div>
          )}
        </label>
      </div>

      <div className="rounded-xl border border-slate-200 bg-white p-5 shadow-sm">
        <div className="mb-3 flex items-center justify-between">
          <h3 className="text-base font-semibold text-slate-900">Data Quality Flags</h3>
          <span className="rounded-full bg-slate-100 px-2.5 py-0.5 text-xs font-semibold text-slate-700">
            Overall Score: {((quality.data?.overall_score ?? 1) * 100).toFixed(1)}%
          </span>
        </div>
        <div className="max-h-96 overflow-y-auto">
          <table className="min-w-full divide-y divide-slate-200 text-xs">
            <thead className="bg-slate-50 text-left font-semibold uppercase text-slate-500">
              <tr>
                <th className="px-3 py-2">Kind</th>
                <th className="px-3 py-2">Meter</th>
                <th className="px-3 py-2">Timestamp</th>
                <th className="px-3 py-2">Detail</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-100">
              {(quality.data?.flags || []).map((f) => (
                <tr key={f.id}>
                  <td className="px-3 py-2">
                    <span className="inline-flex items-center gap-1 rounded bg-amber-50 px-2 py-0.5 font-mono font-medium text-amber-800">
                      <AlertTriangle className="h-3 w-3" /> {f.kind}
                    </span>
                  </td>
                  <td className="px-3 py-2 font-mono text-slate-700">{f.meter}</td>
                  <td className="px-3 py-2 font-mono text-slate-500">{f.ts ? new Date(f.ts).toISOString() : '—'}</td>
                  <td className="px-3 py-2 text-slate-700">{f.detail}</td>
                </tr>
              ))}
              {(!quality.data?.flags || quality.data.flags.length === 0) && (
                <tr>
                  <td colSpan={4} className="px-3 py-6 text-center text-slate-400">No quality flags recorded yet.</td>
                </tr>
              )}
            </tbody>
          </table>
        </div>
      </div>
    </div>
  );
};
