import { StrictMode, lazy, Suspense } from "react";
import { createRoot } from "react-dom/client";
import App from "./App";
import "./index.css";
import SignedBack from "./components/SignedBack";
import { BACK } from "./lib/sign-in";
import { quietScrollbars } from "./lib/scrollbars";

// ?kit in development shows the base components; the import is dropped from the build.
const Kit = import.meta.env.DEV && new URLSearchParams(location.search).has("kit") ? lazy(() => import("./components/Kit")) : null;

// a tab that comes back from the page of a service where the person signed in
const back = ["sign_in_error", BACK].some((k) => new URLSearchParams(location.search).has(k));

quietScrollbars();

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    {Kit ? (
      <Suspense>
        <Kit />
      </Suspense>
    ) : back ? (
      <SignedBack />
    ) : (
      <App />
    )}
  </StrictMode>,
);
