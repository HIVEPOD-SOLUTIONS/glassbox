# Deploying Glassbox with AWS CodePipeline, CodeBuild and CodeDeploy

An AWS-native alternative to the GitHub Actions deploy in `.github/workflows/deploy.yml`. Same server, same `docker-compose.cd.yml`,
same `.env.vm`; different machinery.

```
GitHub push to main
  -> CodePipeline (watches the branch through a GitHub connection)
  -> CodeBuild   builds the 5 images, pushes them to ECR tagged with the commit
  -> [approval]  optional: a person approves (the pipeline does not run the tests)
  -> CodeDeploy  copies the compose file to the server and runs the hooks:
       BeforeInstall   checks .env.vm, installs the AWS CLI if missing
       ApplicationStart  logs in to ECR with the instance role, pulls, recreates
       ValidateService   waits for the site, the API and the log to answer through Caddy
     A failed deployment rolls back to the previous bundle (and so to the previous images).
```

> **Status.** The template passes `cfn-lint`, the scripts pass `shellcheck`, and the build loop, the bundle and the server pre-checks
> were run against stand-ins on a laptop. **None of it has been applied to a real AWS account.** Expect to fix small things on the
> first run, and do it on a quiet day.

## What it does not do

- **It does not run the tests.** GitHub's `ci` workflow still does. The default approval step is there so a person checks that CI is
  green before each deploy (`RequireApproval=false` removes it).
- **It does not manage `.env.vm`.** Settings and secrets stay on the server, edited by hand, as now. A deployment never touches that file.
- **A rollback restores images, not data.** The API applies its database migrations itself when it starts; a rollback after a
  migration ran does not undo it.

## Before you start

1. **Install the CodeDeploy agent on the server** (account that owns the server, in its terminal):
   ```bash
   sudo apt-get update && sudo apt-get install -y ruby-full wget
   cd /tmp && wget https://aws-codedeploy-us-east-1.s3.us-east-1.amazonaws.com/latest/install
   chmod +x ./install && sudo ./install auto
   sudo systemctl status codedeploy-agent
   ```
   The status must say `active (running)`. (Change the region in the URL if the server is not in `us-east-1`.)
2. **The server's `Name` tag must match** the `InstanceTagValue` parameter (default `glassbox`). CodeDeploy finds the server by that tag.
3. **The server's user must be `ubuntu`**, in the `docker` group, with the project in `/home/ubuntu/glassbox` (this is what the scripts assume).
4. **Someone who can install GitHub apps on the organisation** (an owner of `HIVEPOD-SOLUTIONS`) must be at hand for the connection step below.
5. *Optional:* a Secrets Manager secret holding `{"username":"...","password":"..."}` for Docker Hub, so base-image pulls are not
   rate-limited. Pass its ARN as `DockerHubSecretArn`.

## Create the pipeline

In the AWS account that owns the server, in its CloudShell (region `us-east-1`): upload `deploy/aws/pipeline.yaml` with
*Actions, Upload file*, then:

```bash
aws cloudformation deploy \
  --stack-name glassbox-cicd \
  --template-file pipeline.yaml \
  --capabilities CAPABILITY_IAM \
  --parameter-overrides \
      GitHubRepo=HIVEPOD-SOLUTIONS/glassbox \
      Domain=54.235.14.104.sslip.io \
      InstanceTagValue=glassbox \
      InstanceRoleName=glassbox-server \
      NotifyEmail=you@example.com
```

`Domain` is the same value as `DOMAIN` in `.env.vm` and is baked into the web image; the build stops if it is empty.
The stack creates the five ECR repositories, an artifact bucket, the build project, the CodeDeploy application and group, the
pipeline, an optional email alert, and **adds a policy to the server's role** (read the bundle from S3, pull from ECR).

## Authorise GitHub (once, by hand)

The stack's connection starts as *Pending*. In the console open **Developer Tools, Settings, Connections**, open `glassbox-github`,
choose **Update pending connection**, and install the AWS Connector for GitHub app on the organisation. Then, in the pipeline,
choose **Release change**.

## Check it

1. The Build stage takes a while the first time (five images, no cache). Its log is the CloudWatch group `/aws/codebuild/glassbox-build`.
2. Approve the deployment if you kept the approval step.
3. Open the site, and confirm what is running: on the server, `docker ps --format '{{.Names}}  {{.Image}}'` should show images from
   `<account>.dkr.ecr.us-east-1.amazonaws.com/...` tagged with the commit.

## Switch over from the GitHub Actions deploy

Two deployers on one server will race. Once the first AWS deployment is healthy, make `.github/workflows/deploy.yml` manual only
(change its `on:` block to `workflow_dispatch:` alone). Keep the Docker Hub and SSH secrets until you are sure you will not go back.

## Rolling back by hand

- Automatic: a failed `ValidateService` triggers CodeDeploy's rollback to the last good bundle.
- By hand: in the pipeline, open an earlier successful execution and **Release** it again, or in CodeDeploy redeploy an earlier revision.

## Cost

Mostly CodeBuild minutes per deploy; CodePipeline V2, ECR storage (the 30 newest images per repository are kept) and S3 are small.
Check the current AWS price list for your region before relying on a number.
