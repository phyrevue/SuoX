import React from 'react';
import ReactDOM from 'react-dom/client';
import App from './App';
import { I18nProvider, preloadInitialLocale } from './i18n';
import './index.css';

// Locale dictionaries are separate chunks; load the active one before the
// first render so the UI never flashes the English fallback.
void preloadInitialLocale().then(() => {
  ReactDOM.createRoot(document.getElementById('root')!).render(
    <React.StrictMode>
      <I18nProvider>
        <App />
      </I18nProvider>
    </React.StrictMode>,
  );
});
