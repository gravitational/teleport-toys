import {
  ArrowSquareOutIcon, Box, Button,
  ButtonSecondary, ButtonText, ComposedDialog, Dialog, Flex, H2, InfoIcon,
  CodeIcon, GraphIcon, Text, ThemeProvider,
  createThemeSystem, TELEPORT_THEME,
} from '@gravitational/design-system';
import { useEffect, useState } from 'react';
import { Link, Navigate, Route, Routes, useLocation, useNavigate, useParams } from 'react-router';
import styled, { createGlobalStyle } from 'styled-components';
import { ConfiguredThemeProvider } from 'design/ThemeProvider';
import { darkTheme, lightTheme, resolveTheme } from 'design/theme';
import { MainContainer } from 'teleport/Main/MainContainer';
import { SideNavContainer, PanelBackground } from 'teleport/Navigation/Container';
import { CategoryButton } from 'teleport/Navigation/Primitives';
import { zIndexMap } from 'teleport/Navigation/zIndexMap';
import { TopBarContainer } from 'teleport/TopBar/Container';
import beamsDark from 'design/assets/images/beams-dark.svg';
import beamsLight from 'design/assets/images/beams-light.svg';
import { Beams } from 'design/Icon/Icons/Beams';
import { NotFound, Notice, PlusCircleIcon, Pre } from './ui';
import { useObserver } from './useObserver';
import { CreateExperimentPage } from './CreateExperiment';
import { ControllerStatus } from './ControllerStatus';
import { beginLaunch, LaunchSwarmPage } from './Controls';
import { ExperimentPage, ExperimentsPage, LegacyDefinitionRedirect } from './Experiments';
import { BeamsPage } from './Beams';
import { RunsPage, StartPage } from './Runs';
import { RunPage } from './RunPage';
import { UserMenu } from './UserMenu';

const system = createThemeSystem(TELEPORT_THEME.config);
export type Observer = ReturnType<typeof useObserver>;

function initialMode(): 'light' | 'dark' {
  try {
    const saved = localStorage.getItem('beam-swarm-theme');
    if (saved === 'light' || saved === 'dark') return saved;
  } catch { /* A browser may restrict storage. */ }
  return 'dark';
}
export function App() {
  const observer = useObserver();
  const [mode, setMode] = useState(initialMode);
  const [quickstart, setQuickstart] = useState(false);
  const [about, setAbout] = useState(false);
  const [now, setNow] = useState(Date.now());
  const location = useLocation();
  const navigate = useNavigate();
  const create = (mode?: 'standard' | 'yaml') => navigate(mode === 'yaml' ? '/experiments/new?editor=yaml' : '/experiments/new');
  const start = (experiment?: string) => { if (!experiment) { navigate('/experiments'); return; } void beginLaunch(observer, experiment, navigate); };
  const adding = location.pathname === '/experiments/new';
  const section = location.pathname.split('/')[1] || '';
  const controller = observer.workspace.controller;
  useEffect(() => { const tick = setInterval(() => setNow(Date.now()), 1000); return () => clearInterval(tick); }, []);
  const toggleTheme = () => {
    const next = mode === 'dark' ? 'light' : 'dark'; setMode(next);
    try { localStorage.setItem('beam-swarm-theme', next); } catch { /* Optional preference. */ }
  };
  return <ThemeProvider system={system} forcedTheme={mode} storageKey="beam-swarm-color-mode">
    <ConfiguredThemeProvider theme={resolveTheme(mode === 'dark' ? darkTheme : lightTheme)}>
      <NativeScrollbarStyle />
      <PageRoot>
        <TopBarContainer aria-label="Swarms toolbar">
          <Flex alignItems="center" gap={4} px={6} minW={0}>
            <a href="#/" aria-label="Start a swarm"><img src={mode === 'dark' ? beamsDark : beamsLight} alt="Beams" style={{ width: 100, height: 32, objectFit: 'contain' }} /></a>
          </Flex>
          <Flex alignItems="center" gap={3} px={6} minW={0}>
            {controller && <ControllerStatus controller={controller} now={now} />}
            <UserMenu workspace={observer.workspace} mode={mode} onTheme={toggleTheme} onHelp={() => setQuickstart(true)} onAbout={() => setAbout(true)} />
          </Flex>
        </TopBarContainer>
        <MainContainer className="observer-shell">
          <SideNavContainer className="product-rail" as="nav" aria-label="Product navigation" style={{ zIndex: zIndexMap.sideNavContainer }}>
            <PanelBackground />
            <CategoryButton as={Link} to="/swarms" $active={section === 'swarms'} aria-current={section === 'swarms' ? 'page' : undefined}><GraphIcon boxSize={6} />Swarms</CategoryButton>
            <CategoryButton as={Link} to="/experiments" $active={section === 'experiments'} aria-current={section === 'experiments' ? 'page' : undefined}><CodeIcon boxSize={6} />Experiments</CategoryButton>
            <CategoryButton as={Link} to="/beams" $active={section === 'beams'} aria-current={section === 'beams' ? 'page' : undefined}><Beams size={24} />Beams</CategoryButton>
            <RailDivider />
            <CategoryButton type="button" $active={adding} onClick={() => create()}><PlusCircleIcon />Add New</CategoryButton>
            <Box mt="auto" mb={2} position="relative" zIndex={zIndexMap.sideNavButtons}>
              <CategoryButton $active={quickstart} onClick={() => setQuickstart(true)} aria-label="Help & Support"><InfoIcon boxSize={6} />Help</CategoryButton>
            </Box>
          </SideNavContainer>
          <Content as="main" id="main">
            {observer.disconnected && observer.lastSnapshot && <Notice>Updates are delayed. Reconnecting automatically. Showing the last snapshot received at {new Date(observer.lastSnapshot).toISOString().slice(11, 19)} UTC.</Notice>}
            {observer.error && <Notice kind="danger">{observer.error} <ButtonSecondary size="sm" ml={3} onClick={() => window.location.reload()}>Retry</ButtonSecondary></Notice>}
            <Routes>
              <Route path="/" element={<StartPage observer={observer} onCreate={create} />} />
              <Route path="/swarms" element={<RunsPage observer={observer} now={now} onCreate={create} onLaunch={start} />} />
              <Route path="/swarms/new" element={<LaunchSwarmPage observer={observer} />} />
              <Route path="/swarms/:id" element={<RunPage observer={observer} now={now} onStart={start} />} />
              <Route path="/runs" element={<Navigate to="/swarms" replace />} />
              <Route path="/runs/:id" element={<LegacyRunRedirect />} />
              <Route path="/experiments" element={<ExperimentsPage observer={observer} now={now} onCreate={create} onStart={start} />} />
              <Route path="/experiments/new" element={<CreateExperimentPage observer={observer} />} />
              <Route path="/experiments/definitions/:name" element={<LegacyDefinitionRedirect />} />
              <Route path="/experiments/:name" element={<ExperimentPage observer={observer} now={now} onStart={start} />} />
              <Route path="/beams" element={<BeamsPage now={now} />} />
              <Route path="/researchers" element={<Navigate to="/beams" replace />} />
              <Route path="*" element={<NotFound title="Page not found" to="/swarms" label="View swarms">This page does not exist in the Swarms dashboard.</NotFound>} />
            </Routes>
          </Content>
        </MainContainer>
        {about && <ComposedDialog open onOpenChange={details => !details.open && setAbout(false)} contentProps={{ width: 'calc(100vw - 32px)', maxW: '600px' }}>
          <Dialog.Header><Dialog.Title>Swarms</Dialog.Title></Dialog.Header>
          <Dialog.Body><Text mb={4}>Collective research on Teleport Beams.</Text><Flex flexDirection="column" alignItems="flex-start" gap={3}>
            <ButtonText asChild textTransform="none"><a href="/ui-source.tar.gz" download>Dashboard source</a></ButtonText>
            <ButtonText asChild textTransform="none"><a href="/THIRD_PARTY_NOTICES.txt" target="_blank" rel="noopener noreferrer">Third-party notices<ArrowSquareOutIcon boxSize={4} /></a></ButtonText>
          </Flex></Dialog.Body>
          <Dialog.Footer><Button onClick={() => setAbout(false)}>Close</Button></Dialog.Footer><Dialog.CloseTrigger />
        </ComposedDialog>}
        {quickstart && <ComposedDialog open onOpenChange={details => !details.open && setQuickstart(false)} contentProps={{ maxW: '680px' }}>
          <Dialog.Header><Dialog.Title>How Swarms works</Dialog.Title></Dialog.Header>
          <Dialog.Body>
            <Box as="ol" pl={5} mb={4}>
              <Text as="li" mb={3}><Text as="span" fontWeight="bold">Define an experiment.</Text> It sets the goal, how many researchers pursue it, the deadline and how the result is judged. Use Add New to create one.</Text>
              <Text as="li" mb={3}><Text as="span" fontWeight="bold">Launch the experiment.</Text> That starts a swarm: one attempt at the goal. Each researcher gets its own Beam under the researcher Teleport role, which reaches model endpoints but cannot open this dashboard or grant itself an operator role. Create and launch does both steps at once.</Text>
              <Text as="li" mb={3}><Text as="span" fontWeight="bold">Watch and steer it.</Text> Swarms groups each running attempt under its experiment. Hold pauses researchers after their current turn, Resume continues and Stop ends the swarm.</Text>
              <Text as="li"><Text as="span" fontWeight="bold">Read the outcome.</Text> Every swarm ends with one outcome, such as Passed, Goal not reached or Needs review, and says what to do next. Its board, evidence and supervisor journal stay available, including who launched and controlled it. If a swarm's supervisor exits before its researchers are confirmed stopped, Swarm cleans up on its own and shows the progress under Active.</Text>
            </Box>
            <H2 mb={2}>The same steps from the CLI</H2>
            <Pre>{'swarm run my-experiment\nswarm hold | swarm resume | swarm stop'}</Pre>
            <Text mt={4} textStyle="sm" color="text.slightlyMuted">Launching and controlling swarms here requires a Teleport role listed as an operator role for this swarm. Every launch and control action is journaled with the Teleport user who made it.</Text>
          </Dialog.Body>
          <Dialog.Footer><ButtonSecondary asChild><a href="https://goteleport.com/docs/beams/" target="_blank" rel="noopener noreferrer">Beams documentation<ArrowSquareOutIcon boxSize={4} /></a></ButtonSecondary><Button onClick={() => setQuickstart(false)}>Got it</Button></Dialog.Footer>
          <Dialog.CloseTrigger />
        </ComposedDialog>}
      </PageRoot>
    </ConfiguredThemeProvider>
  </ThemeProvider>;
}
function LegacyRunRedirect() {
  const { id = '' } = useParams();
  return <Navigate to={`/swarms/${encodeURIComponent(id)}`} replace />;
}
const NativeScrollbarStyle = createGlobalStyle`
  * {
    scrollbar-color: ${p => p.theme.colors.spotBackground[2]} transparent;
  }
`;

const PageRoot = styled.div`
  height: 100dvh;
  --toolbar-height: ${p => p.theme.topBarHeight[0]}px;
  display: flex;
  flex-direction: column;
  .observer-shell { min-height: 0; }
  .product-rail { height: calc(100dvh - var(--toolbar-height)); }
  @media (min-width: ${p => p.theme.breakpoints.small}) { --toolbar-height: ${p => p.theme.topBarHeight[1]}px; }
  @media (max-width: 600px) { .controller-name { display: none; } }
  @media (prefers-reduced-motion: reduce) { [aria-busy='true'] * { animation: none !important; } }
`;
const RailDivider = styled.hr`
  width: 52px; margin: ${p => p.theme.space[1]}px auto;
  border: 0; border-top: 1px solid ${p => p.theme.colors.interactive.tonal.neutral[2]};
`;
const Content = styled.div`
  margin-left: var(--sidenav-width);
  flex: 1; width: 0; min-width: 0;
  overflow-y: auto;
  > [role='alert'] { margin: ${p => p.theme.space[4]}px ${p => p.theme.space[6]}px; }
  @media (max-width: 600px) {
    .feature-box { padding-left: ${p => p.theme.space[3]}px; padding-right: ${p => p.theme.space[3]}px; }
    .feature-header { margin-left: ${p => -p.theme.space[3]}px; margin-right: ${p => -p.theme.space[3]}px; padding-left: ${p => p.theme.space[3]}px; padding-right: ${p => p.theme.space[3]}px; min-height: 56px; height: auto; flex-wrap: wrap; gap: 8px; padding-top: 12px; padding-bottom: 12px; }
    .feature-header h1 { white-space: normal; overflow-wrap: anywhere; }
    .list-quickstart { display: none; }
  }
`;
