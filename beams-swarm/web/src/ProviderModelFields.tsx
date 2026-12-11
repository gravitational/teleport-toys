import { Box, CaretDownIcon, ComposedField, Flex, Input, Text } from '@gravitational/design-system';
import { SlideTabs } from 'design/SlideTabs';

export const providers = ['claude', 'codex'] as const;
export type Provider = typeof providers[number];
export const providerName = { claude: 'Claude', codex: 'Codex' };

export function ModelField({ model, onModel, models, pricedModels = models, label = 'Model', custom = false, budgeted = false }: {
  model: string; onModel: (value: string) => void; models: string[];
  label?: string; custom?: boolean; budgeted?: boolean; pricedModels?: string[];
}) {
  const choices = model && !models.includes(model) ? [model, ...models] : models;
  return <ComposedField label={label} flex="1" minW="220px" helperText={custom ? 'Configured outside this form.' : budgeted ? 'Models without estimates require budgeting to be off.' : 'Choose a model or use the provider default.'}>
    <Box position="relative">
      <Input asChild pr={9}><select aria-label={label} value={model} onChange={event => onModel(event.target.value)} disabled={custom} style={{ appearance: 'none' }}>
        {(!budgeted || !model) && <option value="">{budgeted ? 'Choose a model' : 'Provider default'}</option>}
        {choices.map(value => <option key={value} value={value} disabled={budgeted && !pricedModels.includes(value)}>{value}{budgeted && !pricedModels.includes(value) ? " (no price estimate)" : ""}</option>)}
      </select></Input>
      <CaretDownIcon position="absolute" right={3} top="50%" transform="translateY(-50%)" pointerEvents="none" boxSize={4} />
    </Box>
  </ComposedField>;
}

export function ProviderModelFields({ provider, model, onProvider, onModel, models, pricedModels, budgeted = false, title = 'Provider', modelLabel = 'Model', custom = false }: {
  provider: string; model: string; onProvider: (value: Provider) => void; onModel: (value: string) => void;
  models: string[]; pricedModels?: string[]; budgeted?: boolean; title?: string; modelLabel?: string; custom?: boolean;
}) {
  return <Flex gap={4} flexWrap="wrap" alignItems="flex-start">
    <Box role="group" aria-label={title} minW="180px" flex="1">
      <Text textStyle="body2" fontWeight="medium" mb={2}>{title}</Text>
      {custom ? <Text textStyle="sm">Custom runner</Text> : <SlideTabs size="small" intent="neutral" fitContent tabs={providers.map(p => ({ key: p, title: providerName[p] }))} activeIndex={providers.indexOf(provider as Provider)} onChange={index => onProvider(providers[index])} />}
    </Box>
    <ModelField model={model} onModel={onModel} models={models} pricedModels={pricedModels} label={modelLabel} custom={custom} budgeted={budgeted} />
  </Flex>;
}
