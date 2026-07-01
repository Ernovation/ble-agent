#!/usr/bin/env bash
# gen-certs.sh — Generate a self-signed CA and per-entity TLS certificates
# for use with the BLE agent / controller MQTT setup.
#
# Usage:
#   ./scripts/gen-certs.sh [output-dir] [agent-id1 agent-id2 ...]
#
# Examples:
#   ./scripts/gen-certs.sh certs router-01 router-02 controller-01
#   ./scripts/gen-certs.sh /etc/ble-agent/certs router-01
#
# Environment variables:
#   BROKER_HOSTNAME - Hostname for broker certificate (default: mqtt-broker)
#   BROKER_IPS      - Comma-separated IPs for broker SAN (e.g., "192.168.1.5,10.0.0.5")

set -euo pipefail

OUTDIR="${1:-certs}"
shift || true
ENTITIES=("${@:-router-01 controller-01}")
BROKER_HOSTNAME="${BROKER_HOSTNAME:-mqtt-broker}"
BROKER_IPS="${BROKER_IPS:-}"

mkdir -p "${OUTDIR}"

DAYS=3650
KEYSIZE=4096

echo "==> Output directory: ${OUTDIR}"
echo "==> Entities: ${ENTITIES[*]}"
echo "==> Broker hostname: ${BROKER_HOSTNAME}"
if [[ -n "${BROKER_IPS}" ]]; then
  echo "==> Broker IPs: ${BROKER_IPS}"
fi
echo ""

# ─── Certificate Authority ────────────────────────────────────────────────────
if [[ ! -f "${OUTDIR}/ca.key" ]]; then
  echo "--- Generating CA key and certificate"
  openssl genrsa -out "${OUTDIR}/ca.key" ${KEYSIZE}
  openssl req -new -x509 -days ${DAYS} \
    -key "${OUTDIR}/ca.key" \
    -out "${OUTDIR}/ca.crt" \
    -subj "/CN=BLE-Agent-CA/O=PowerView/OU=BLE"
  echo "    CA certificate: ${OUTDIR}/ca.crt"
else
  echo "--- Reusing existing CA"
fi

# ─── MQTT Broker certificate ──────────────────────────────────────────────────
if [[ ! -f "${OUTDIR}/broker.crt" ]]; then
  echo "--- Generating broker certificate"
  openssl genrsa -out "${OUTDIR}/broker.key" ${KEYSIZE}
  
  # Create a config file with Subject Alternative Names (SANs)
  # This allows the certificate to be valid for both hostnames and IP addresses
  cat > "${OUTDIR}/broker-san.cnf" <<EOF
[req]
distinguished_name = req_distinguished_name
req_extensions = v3_req
prompt = no

[req_distinguished_name]
CN = ${BROKER_HOSTNAME}
O = PowerView
OU = BLE

[v3_req]
subjectAltName = @alt_names

[alt_names]
DNS.1 = ${BROKER_HOSTNAME}
DNS.2 = localhost
IP.1 = 127.0.0.1
EOF

  # Add user-specified IPs to SANs
  if [[ -n "${BROKER_IPS}" ]]; then
    IFS=',' read -ra IPS <<< "${BROKER_IPS}"
    IP_IDX=2
    for IP in "${IPS[@]}"; do
      echo "IP.${IP_IDX} = ${IP}" >> "${OUTDIR}/broker-san.cnf"
      ((IP_IDX++))
    done
  fi
  
  openssl req -new \
    -key "${OUTDIR}/broker.key" \
    -out "${OUTDIR}/broker.csr" \
    -config "${OUTDIR}/broker-san.cnf"
  openssl x509 -req -days ${DAYS} \
    -in  "${OUTDIR}/broker.csr" \
    -CA  "${OUTDIR}/ca.crt" \
    -CAkey "${OUTDIR}/ca.key" \
    -CAcreateserial \
    -extensions v3_req \
    -extfile "${OUTDIR}/broker-san.cnf" \
    -out "${OUTDIR}/broker.crt"
  rm -f "${OUTDIR}/broker.csr" "${OUTDIR}/broker-san.cnf"
  echo "    Broker certificate: ${OUTDIR}/broker.crt"
fi

# ─── Per-entity certificates ──────────────────────────────────────────────────
for ENTITY in "${ENTITIES[@]}"; do
  echo "--- Generating certificate for: ${ENTITY}"
  KEYFILE="${OUTDIR}/${ENTITY}.key"
  CSRFILE="${OUTDIR}/${ENTITY}.csr"
  CRTFILE="${OUTDIR}/${ENTITY}.crt"

  openssl genrsa -out "${KEYFILE}" ${KEYSIZE}
  openssl req -new \
    -key "${KEYFILE}" \
    -out "${CSRFILE}" \
    -subj "/CN=${ENTITY}/O=PowerView/OU=BLE"
  openssl x509 -req -days ${DAYS} \
    -in  "${CSRFILE}" \
    -CA  "${OUTDIR}/ca.crt" \
    -CAkey "${OUTDIR}/ca.key" \
    -CAcreateserial \
    -out "${CRTFILE}"
  rm -f "${CSRFILE}"
  echo "    ${CRTFILE}"
done

echo ""
echo "==> Done.  Distribute the following files:"
echo ""
echo "  To the MQTT broker:"
echo "    ${OUTDIR}/ca.crt"
echo "    ${OUTDIR}/broker.crt"
echo "    ${OUTDIR}/broker.key"
echo ""
for ENTITY in "${ENTITIES[@]}"; do
  echo "  To ${ENTITY}:"
  echo "    ${OUTDIR}/ca.crt"
  echo "    ${OUTDIR}/${ENTITY}.crt"
  echo "    ${OUTDIR}/${ENTITY}.key"
  echo ""
done

chmod 600 "${OUTDIR}"/*.key
echo "==> Private keys locked to 600."
