import { useEffect, useState } from 'react';
import { readJSON } from './useObserver';

type ModelChoices = Record<string, string[]>;
export type ModelCatalog = { models: ModelChoices; budget_models: ModelChoices; budget_error?: string };

export function useModelCatalog(experiment?: string) {
  const [catalog, setCatalog] = useState<ModelCatalog>({ models: {}, budget_models: {} });
  const [error, setError] = useState('');
  useEffect(() => {
    const controller = new AbortController();
    const query = experiment ? `?experiment=${encodeURIComponent(experiment)}` : '';
    void readJSON<ModelCatalog>(`/api/models${query}`, controller.signal).then(value => {
      if (!controller.signal.aborted) { setCatalog(value); setError(''); }
    }).catch(() => {
      if (!controller.signal.aborted) setError('Could not load configured models.');
    });
    return () => controller.abort();
  }, [experiment]);
  return { models: catalog.models, budgetModels: catalog.budget_models, error: error || catalog.budget_error || '' };
}
