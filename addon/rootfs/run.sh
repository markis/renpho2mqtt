#!/usr/bin/with-contenv bashio
# shellcheck shell=bash

bashio::log.info "Starting Renpho BLE to MQTT..."

# The binary fetches MQTT credentials from the Supervisor API when no host is
# configured, so no environment wrangling is needed here.
exec /usr/bin/renpho2mqtt
