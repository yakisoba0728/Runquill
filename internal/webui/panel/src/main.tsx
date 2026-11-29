// Entry: language (Korean loads its catalogue first) → session (or the sample panel) → render.
// index.html carries data-mode="demo"; the manager serves it as data-mode="live".
import "@yakihyuk0728/stratum-ui/stratum.css";
import "./panel.css";
import { createRoot } from "react-dom/client";
import { answerSamples, onUnauthorized, request, type ApiError } from "./api";
import { preferredLanguage, setLanguage } from "./i18n";
import { live } from "./live";
import { setUser, useUser, watchUser } from "./session";
import { Shell } from "./Shell";
import { SignIn, takeSignInReason } from "./SignIn";
import type { User } from "./types";

const root = createRoot(document.getElementById("root")!);
let unwatch = () => {};

function signedOut(reason: string, focus: boolean) {
  live.stop();
  unwatch();
  setUser(null);
  root.render(<SignIn reason={reason} focus={focus} />);
}

/** The shell follows the session store, so a role read again from /api/me re-renders the nav and the screen. */
function LiveShell() {
  const user = useUser();
  return user ? <Shell user={user} /> : null;
}

async function start() {
  await setLanguage(preferredLanguage());
  if (document.body.dataset.mode === "demo") {
    const { answer, sample } = await import("./demo");
    answerSamples(answer);
    live.sample(sample("first").snapshot);
    root.render(<Shell user={null} sample={sample} />);
    return;
  }
  const reason = takeSignInReason();
  let user: User;
  try {
    user = await request<User>("./api/me");
  } catch (error) {
    signedOut((error as ApiError).status === 401 ? reason : "The panel could not check your session. Try again later.", false);
    return;
  }
  // Any later 401 (a request or /snapshot) ends the session: the shell unmounts, closing open dialogs.
  onUnauthorized(() => signedOut("Your session ended. Sign in again to view the fleet.", true));
  setUser(user);
  unwatch = watchUser();
  live.start();
  root.render(<LiveShell />);
}

void start();
