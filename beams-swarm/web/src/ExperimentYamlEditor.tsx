import { Box, Text } from '@gravitational/design-system';
import styled from 'styled-components';
import { Notice } from './ui';

export function ExperimentYamlEditor({ value, onChange }: { value: string; onChange: (value: string) => void }) {
  return <Box display="flex" flexDirection="column" minH="520px" height="100%">
    <Notice kind="info">
      Not all YAML edits can be represented in the standard editor. You may have to revert changes in the YAML if you return to using the standard editor.
    </Notice>
    <Text textStyle="xs" color="text.muted" mb={2}>Experiment YAML</Text>
    <YamlTextArea
      aria-label="Experiment YAML"
      spellCheck={false}
      autoCapitalize="off"
      autoCorrect="off"
      value={value}
      onChange={event => onChange(event.target.value)}
    />
  </Box>;
}

const YamlTextArea = styled.textarea`
  box-sizing: border-box;
  flex: 1 1 auto;
  min-height: 440px;
  width: 100%;
  resize: none;
  border: ${p => p.theme.borders[1]} ${p => p.theme.colors.interactive.tonal.neutral[2]};
  border-radius: ${p => p.theme.radii[2]}px;
  outline: none;
  background: ${p => p.theme.colors.levels.deep};
  color: ${p => p.theme.colors.text.main};
  caret-color: ${p => p.theme.colors.brand};
  font-family: ${p => p.theme.fonts.mono};
  font-size: 14px;
  line-height: 1.55;
  padding: ${p => p.theme.space[3]}px ${p => p.theme.space[4]}px;
  tab-size: 2;
  white-space: pre;
  overflow: auto;
  &:focus-visible {
    box-shadow: 0 0 0 2px ${p => p.theme.colors.brand};
    border-color: transparent;
  }
`;
