import { redirect } from "next/navigation";

export default function Home() {
  redirect("/ctf/challenges");
  return <>Coming Soon</>;
}
