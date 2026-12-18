export const featureFaq = [
  {
    question: "What does Hardvoxel do?",
    answer:
      "It runs prebuilt OCI images on a Linux server you control. A local daemon deploys containers, checks their health, and routes domains through embedded Caddy with automatic TLS. A CLI talks to the daemon over HTTPS.",
  },
  {
    question: "Does it build container images?",
    answer:
      "No. Build and push the image with your own pipeline, then point Hardvoxel at the exact tag.",
  },
  {
    question: "Is it a Docker Compose replacement?",
    answer:
      "No. It targets one server and does not build images, interpolate Compose files, or manage a cluster. It does support multiple services, health checks, named volumes, and project networks.",
  },
  {
    question: "Does it handle domains and TLS?",
    answer:
      "Yes. Give a service a domain and Hardvoxel configures Caddy to obtain and renew its certificate automatically.",
  },
  {
    question: "Is it production-ready?",
    answer:
      "It is a v1 preview. The core deploy, rollback, secrets, upgrade, and alpha migration paths are tested, but the first tagged release is still pending. The schema may change before v1.",
  },
];

export const featureFaqSchema = {
  "@context": "https://schema.org",
  "@type": "FAQPage",
  mainEntity: featureFaq.map((item) => ({
    "@type": "Question",
    name: item.question,
    acceptedAnswer: { "@type": "Answer", text: item.answer },
  })),
};
