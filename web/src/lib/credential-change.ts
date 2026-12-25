import { getToken } from "./api";
import { credentialEpoch } from "./credential-epoch";

interface CredentialSnapshot {
  token: string;
  epoch: string;
}

/** Per-store observation state initialized when the store module loads. A later publication is a real credential
 *  transition only when the bearer token or shared epoch actually differs. Cookie/proxy-only authentication can have
 *  an empty bearer token, so emptiness alone never proves a sign-out. */
export function credentialChangeTracker() {
  const snapshot = (): CredentialSnapshot => ({ token: getToken(), epoch: credentialEpoch() });
  let observed = snapshot();
  return (): boolean => {
    const next = snapshot();
    const changed = next.token !== observed.token || next.epoch !== observed.epoch;
    observed = next;
    return changed;
  };
}
