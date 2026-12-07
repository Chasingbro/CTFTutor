"use client";

import * as React from "react";
import { useRouter } from "next/navigation";

export default function LegacyChatRedirectPage() {
  const router = useRouter();
  React.useEffect(() => {
    router.replace("/ctf/challenges");
  }, [router]);
  return null;
}
