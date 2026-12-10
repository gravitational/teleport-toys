import { Box, ComposedField, ComposedToggle, Input, Text } from '@gravitational/design-system';
import { budgetMoney } from './Budget';

export function BudgetSettings({ enabled, onEnabledChange, amount, onAmountChange, researchers, modelsError = '', summary = false }: {
  enabled: boolean; onEnabledChange: (enabled: boolean) => void;
  amount: number | string; onAmountChange: (value: string) => void;
  researchers: number; modelsError?: string; summary?: boolean;
}) {
  const value = Number(amount);
  const error = !Number.isFinite(value) || value < 0.000001 || value > 1e6 ? 'Use a positive budget per researcher.' : '';
  return <Box borderTop="1px solid" borderColor="interactive.tonal.neutral.1" pt={4}>
    <ComposedToggle isToggled={enabled} onToggle={() => onEnabledChange(!enabled)} label="Set an inference budget" />
    {enabled && <Box mt={3}>
      <ComposedField label="Budget per researcher (USD)" invalid={Boolean(error)} errorMessage={error}>
        <Input type="number" min={0.000001} step="any" value={amount} onChange={event => onAmountChange(event.target.value)} />
      </ComposedField>
      {modelsError && <Text role="alert" textStyle="sm" color="interactive.solid.danger.default" mt={2}>{modelsError}</Text>}
      {!error && researchers > 0 && <Text textStyle="xs" color="text.muted" mt={2}>Research allowance: {researchers} × {budgetMoney(value)} = {budgetMoney(researchers * value)}.</Text>}
      {summary && <Text textStyle="xs" color="text.muted" mt={2}>Final summary spend is additional to the research allowance.</Text>}
    </Box>}
  </Box>;
}
