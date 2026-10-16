* What is this project about? * 

* i created kubernets using kind, try to execute io-operator using this kubernetes * 

* I fixed addons.fdsa.in_persistentvolumeclaimlimiteds.yaml, please try again * 

* Yes please, clean up all pvcl resources * 

* Add two parameters to the pvcl. Examples:  storage: 3Gi speedlimit: 1Mis. Storage is Gibibytes or Mebibytes or Kebibytes, speedlimit is gebibytes per seconds or mebibytes per second or kebibytes per second * 

* now let's add code for creating pvc when pvcl created * 

* let's add pod defiinition to config/samples and this pod should using pvc, which was created using pvcl * 


* big prompt * 
```
        POD=$(echo $i |awk -F, '{print $1}')
        CLASS=$(echo $i |awk -F, '{print $2}'| tr '[:upper:]' '[:lower:]')
        PID=$(docker inspect $(docker ps |grep ${CONTAINER}_${POD}|awk '{print $1}') |grep "\"Pid\""|awk '{print $2}'  |sed 's/,//')
        CGROUP=$(cat /proc/$PID/cgroup |sed 's/0:://g'| sed 's/\/\.\.//g')
        CGROUP="/kubepods.slice/kubepods-${CLASS}.slice/$CGROUP"
        DISKID=$(lsblk |grep "^vda" |awk '{print $2}')
        echo "we found in pod $POD pid $PID and CGROUP=$CGROUP DISKID=$DISKID"
        if [ "$ADD_WBPS" == "yes" ] && [ -f /sys/fs/cgroup/$CGROUP/io.max ] && [ -f /proc/$PID/cgroup ]; then
          echo "CGROUP=$CGROUP"
          echo "$DISKID wbps=$WBPS"> /sys/fs/cgroup/$CGROUP/io.max
        fi 
This is example for setting speed limit for pods from bash script. Let's add this logic to io-operator. When some pod mount pvc, which was created using pvcl, speed limit should be applyed.
```

* please point me to code where controller decide apply io limits to pod or not * 


