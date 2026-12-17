#!/usr/bin/env bash
# Values go through stdin, never a command line, where other processes could read them.
set -euo pipefail

prefix="${1:?usage: set-secrets.sh <parameter prefix>}"

put() { # put <name>, value on stdin
  aws ssm put-parameter --name "$prefix/$1" --type SecureString --overwrite \
    --value file:///dev/stdin --output text >/dev/null
  echo "  saved $prefix/$1"
}

ask() { # ask <name> <what it is>
  local value
  read -rsp "$1 ($2), Enter to skip: " value
  echo
  [ -z "$value" ] || printf '%s' "$value" | put "$1"
}

ask GITHUB-APP-ID "the GitHub App's numeric ID"

read -rp "GITHUB-APP-PRIVATE-KEY, path to the .pem file, Enter to skip: " pem
[ -z "$pem" ] || put GITHUB-APP-PRIVATE-KEY < "${pem/#\~/$HOME}"

ask RESEND-API-KEY "Resend API key"
ask DIGEST-EMAIL-TO "address the digest goes to"
ask DEEPSEEK-API-KEY "optional, DeepSeek API key"
