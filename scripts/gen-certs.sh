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

set -euo pipefail

OUTDIR="${1:-certs}"
shift || true
ENTITIES=("${@:-router-01 controller-01}")

mkdir -p "${OUTDIR}"

DAYS=3650
KEYSIZE=4096

echo "==> Output directory: ${OUTDIR}"
echo "==> Entities: ${ENTITIES[*]}"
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
  openssl req -new \
    -key "${OUTDIR}/broker.key" \
    -out "${OUTDIR}/broker.csr" \
    -subj "/CN=mqtt-broker/O=PowerView/OU=BLE"
  openssl x509 -req -days ${DAYS} \
    -in  "${OUTDIR}/broker.csr" \
    -CA  "${OUTDIR}/ca.crt" \
    -CAkey "${OUTDIR}/ca.key" \
    -CAcreateserial \
    -out "${OUTDIR}/broker.crt"
  rm -f "${OUTDIR}/broker.csr"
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
