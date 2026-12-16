import { DonorAccount } from "@/components/donor-account";

export const metadata = { title: "My account" };

// A donor's private account: sign in with a passkey, see the wallet made for them, give from it, and keep their gifts and tracking links.
export default function AccountPage() {
  return (
    <main className="col stack-16" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">My account</h1>
        <p className="support">A private place for your wallet, your gifts and the tracking link of each. Nothing here is on the public record.</p>
      </div>
      <DonorAccount />
    </main>
  );
}
