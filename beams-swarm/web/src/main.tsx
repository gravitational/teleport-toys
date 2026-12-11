import { createRoot } from 'react-dom/client';
import { HashRouter } from 'react-router';
import { App } from './App';

// Preserve links issued by the original observer.
if (/^#run-[A-Za-z0-9]+$/.test(location.hash)) {
  history.replaceState(null, '', `#/swarms/${location.hash.slice(1)}`);
}
createRoot(document.getElementById('root')!).render(<HashRouter><App /></HashRouter>);
