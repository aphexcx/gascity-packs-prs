Usage: gc teams enroll --code <code> --name <box name>

Exchange a one-use operator code for this box's ingress credential.
Set TEAMS_GATEWAY_URL and TEAMS_GATEWAY_CREDENTIAL in the service secrets
file and restart the service first. The latter names a file that enrollment
writes with mode 0600. The running service finds it within two seconds and
needs no other restart.
