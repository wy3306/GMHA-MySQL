#!/usr/bin/env bash
# Isolated disposable MySQL nodes, no production configuration or host mounts.
set -euo pipefail
cd "$(dirname "$0")/.."
export GMHA_DRILL="gmha-drill-$(openssl rand -hex 5)"
export DRILL_PASS="$(openssl rand -hex 16)"
network="$GMHA_DRILL-net"
created=()
cleanup(){
 for id in "${created[@]}"; do docker rm -fv "$id" >/dev/null || true; done
 docker network rm "$network" >/dev/null || true
 rm -f "$stage/drill"; rmdir "$stage"
}
stage=$(mktemp -d)
image=${MYSQL_IMAGE:-mysql:8.4}
case "$image" in
 mysql:8.0) reset="RESET MASTER";;
 mysql:8.4) reset="RESET BINARY LOGS AND GTIDS";;
 *) echo "Expected local mysql:8.0 or mysql:8.4" >&2; exit 1;;
esac
arch=$(docker image inspect "$image" --format '{{.Architecture}}')
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c ./internal/app -o "$stage/drill"
docker network create --internal "$network" >/dev/null
trap cleanup EXIT
group=ad1b1710-28fd-4f58-8888-687c8a78c640
for n in 1 2 3 4 5 6; do
 opts=(--sync-binlog=1)
 if (( n <= 3 )); then
 opts=(--plugin-load-add=group_replication.so --loose-group-replication-group-name="$group" --loose-group-replication-local-address="n$n:33061" --loose-group-replication-group-seeds=n1:33061,n2:33061,n3:33061 --loose-group-replication-start-on-boot=OFF --loose-group-replication-ssl-mode=REQUIRED --loose-group-replication-recovery-use-ssl=ON --loose-group-replication-member-expel-timeout=1)
 fi
 if [[ "$image" == mysql:8.0 ]];then opts+=(--binlog-transaction-dependency-tracking=WRITESET);fi
 id=$(docker run -d --pull=never --name "$GMHA_DRILL-$n" --hostname "n$n" --network "$network" --network-alias "n$n" -e MYSQL_ROOT_PASSWORD="$DRILL_PASS" "$image" --server-id="$n" --report-host="n$n" --gtid-mode=ON --enforce-gtid-consistency=ON --log-replica-updates=ON --innodb-buffer-pool-size=64M "${opts[@]}")
 created+=("$id")
done
sql(){ docker exec -e MYSQL_PWD="$DRILL_PASS" "$GMHA_DRILL-$1" mysql -uroot -NBe "$2"; }
for n in 1 2 3 4 5 6; do
 for _ in {1..90}; do
 if [[ $(docker inspect -f "{{.State.Running}}" "$GMHA_DRILL-$n") != true ]];then docker logs "$GMHA_DRILL-$n" 2>&1 | tail -10;exit 1;fi
 if docker exec "$GMHA_DRILL-$n" mysqladmin -h127.0.0.1 ping >/dev/null 2>&1;then break;fi
 sleep 1
 done
 sql "$n" "$reset; SET sql_log_bin=0; CREATE USER 'mha'@'%' IDENTIFIED BY '$DRILL_PASS'; GRANT ALL ON *.* TO 'mha'@'%'; GRANT SYSTEM_VARIABLES_ADMIN,REPLICATION_SLAVE_ADMIN,CONNECTION_ADMIN,PERSIST_RO_VARIABLES_ADMIN ON *.* TO 'mha'@'%';"
 if (( n<=3 ));then
 sql "$n" "CHANGE REPLICATION SOURCE TO SOURCE_USER='mha', SOURCE_PASSWORD='$DRILL_PASS' FOR CHANNEL 'group_replication_recovery';"
 if (( n==1 ));then sql 1 "SET GLOBAL group_replication_bootstrap_group=ON; START GROUP_REPLICATION; SET GLOBAL group_replication_bootstrap_group=OFF";else sql "$n" "START GROUP_REPLICATION";fi
 elif (( n>4 ));then
 sql "$n" "CHANGE REPLICATION SOURCE TO SOURCE_HOST='n4',SOURCE_USER='mha',SOURCE_PASSWORD='$DRILL_PASS',SOURCE_AUTO_POSITION=1,SOURCE_CONNECT_RETRY=1,GET_SOURCE_PUBLIC_KEY=1;START REPLICA;SET PERSIST super_read_only=ON;"
 fi
done
sql 1 "SET PERSIST group_replication_start_on_boot=ON;SET PERSIST_ONLY super_read_only=ON"
sql 1 "select @@version,member_host,member_state,member_role from performance_schema.replication_group_members"
sql 4 "select @@version"
docker cp "$stage/drill" "$GMHA_DRILL-6:/tmp/drill"
docker exec -e DRILL_PASS "$GMHA_DRILL-6" /tmp/drill -test.run '^TestDockerHADrill$' -test.v -test.timeout=4m | while IFS= read -r line;do
 echo "$line"
 case "$line" in
  KILL1|KILL4) docker kill "$GMHA_DRILL-${line:4}" >/dev/null ;;
  START1|START4) docker start "$GMHA_DRILL-${line:5}" >/dev/null ;;
 esac
done
