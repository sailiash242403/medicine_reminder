
pipeline {
    agent any

    options {
        timestamps()
        disableConcurrentBuilds()
        timeout(time: 45, unit: 'MINUTES')
    }

    environment {
        IMAGE_NAME = 'thatavarthi403/medicine_reminder'

        NAMESPACE = 'medicine-reminder'
        DEPLOYMENT = 'medicine-reminder'
        CONTAINER_NAME = 'medicine-reminder'

        SMOKE_TEST_URL = 'http://host.docker.internal:30763/'

        DEPLOYMENT_ATTEMPTED = 'false'
        PREVIOUS_IMAGE = ''
    }

    stages {

        // --------------------------------------------------
        // 1. CHECKOUT
        // --------------------------------------------------

        stage('Checkout') {
            steps {
                git branch: 'main',
                    url: 'https://github.com/sailiash242403/medicine_reminder.git'
            }
        }

        // --------------------------------------------------
        // 2. GO DEPENDENCIES
        // --------------------------------------------------

        stage('Go Dependencies') {
            steps {
                sh '''
                    set -eu

                    go version
                    go mod download
                    go mod verify
                '''
            }
        }

        
        
        // --------------------------------------------------
        // 3. DATABASE INTEGRATION TESTS
        // --------------------------------------------------

        stage('Database Integration Tests') {
            steps {
                sh '''
                    set -eu

                    DB_CONTAINER="medicine-reminder-test-db-${BUILD_NUMBER}"

                    cleanup() {
                        docker rm -f "$DB_CONTAINER" >/dev/null 2>&1 || true
                    }

                    trap cleanup EXIT

                    echo "Starting isolated PostgreSQL 16..."

                    docker run -d \
                      --name "$DB_CONTAINER" \
                      --network ci-net \
                      -e POSTGRES_USER=app \
                      -e POSTGRES_PASSWORD=app_password \
                      -e POSTGRES_DB=registerdb_test \
                      --health-cmd="pg_isready -U app -d registerdb_test" \
                      --health-interval=2s \
                      --health-timeout=3s \
                      --health-retries=30 \
                      postgres:16

                    echo "Waiting for PostgreSQL health check..."

                    READY=0

                    for i in $(seq 1 30); do
                        STATUS=$(docker inspect \
                          --format '{{.State.Health.Status}}' \
                          "$DB_CONTAINER")

                        echo "PostgreSQL health: $STATUS"

                        if [ "$STATUS" = "healthy" ]; then
                            READY=1
                            break
                        fi

                        if [ "$STATUS" = "unhealthy" ]; then
                            docker logs "$DB_CONTAINER"
                            exit 1
                        fi

                        sleep 2
                    done

                    if [ "$READY" -ne 1 ]; then
                        echo "PostgreSQL readiness timeout."
                        docker logs "$DB_CONTAINER"
                        exit 1
                    fi

                    export TEST_DATABASE_URL="postgres://app:app_password@${DB_CONTAINER}:5432/registerdb_test?sslmode=disable"

                    echo "Running database integration tests..."

                    go test -v ./...

                    echo "Database integration tests passed."
                '''
            }
        }


        
        // --------------------------------------------------
        // 4. UNIT TESTS
        // --------------------------------------------------

        stage('Unit Tests and Coverage') {
            steps {
                sh '''
                    set -eu

                    go test -v -coverprofile=coverage.out ./...
                    go tool cover -func=coverage.out
                '''
            }
        }

        // --------------------------------------------------
        // 5. GO VET
        // --------------------------------------------------

        stage('Go Vet') {
            steps {
                sh 'go vet ./...'
            }
        }

        // --------------------------------------------------
        // 6. TRIVY FILESYSTEM SCAN
        // --------------------------------------------------

        stage('Trivy Filesystem Scan') {
            steps {
                sh '''
                    set -eu

                    mkdir -p reports

                    trivy fs \
                      --scanners vuln,misconfig \
                      --format json \
                      --output reports/filesystem-scan.json \
                      .

                    trivy fs \
                      --scanners secret \
                      --format table \
                      .
                '''
            }
        }

        // --------------------------------------------------
        // 7. SONARQUBE ANALYSIS
        // --------------------------------------------------

        stage('SonarQube Analysis') {
            steps {
                withSonarQubeEnv('SonarQube') {
                    script {
                        def scanner = tool 'SonarScanner'

                        sh """
                            ${scanner}/bin/sonar-scanner
                        """
                    }
                }
            }
        }

        // --------------------------------------------------
        // 8. QUALITY GATE
        // --------------------------------------------------

        stage('Quality Gate') {
            steps {
                timeout(time: 5, unit: 'MINUTES') {
                    waitForQualityGate abortPipeline: true
                }
            }
        }

        // --------------------------------------------------
        // 9. DOCKER BUILD
        // --------------------------------------------------

        stage('Docker Build') {
            steps {
                sh '''
                    set -eu

                    docker build \
                      -t ${IMAGE_NAME}:${BUILD_NUMBER} \
                      -t ${IMAGE_NAME}:latest \
                      .
                '''
            }
        }

        // --------------------------------------------------
        // 10. TRIVY IMAGE SCAN
        // --------------------------------------------------

        stage('Trivy Docker Image Scan') {
            steps {
                sh '''
                    set -eu

                    mkdir -p reports

                    trivy image \
                      --severity HIGH,CRITICAL \
                      --exit-code 1 \
                      --format json \
                      --output reports/image-scan.json \
                      ${IMAGE_NAME}:${BUILD_NUMBER}
                '''
            }
        }

        // --------------------------------------------------
        // 11. DOCKER HUB PUSH
        // --------------------------------------------------

        stage('Docker Push') {
            steps {
                withCredentials([
                    usernamePassword(
                        credentialsId: 'dockerhub-creds',
                        usernameVariable: 'DOCKER_USER',
                        passwordVariable: 'DOCKER_PASS'
                    )
                ]) {
                    sh '''
                        set -eu

                        echo "$DOCKER_PASS" | docker login \
                          -u "$DOCKER_USER" \
                          --password-stdin

                        docker push ${IMAGE_NAME}:${BUILD_NUMBER}
                        docker push ${IMAGE_NAME}:latest

                        docker logout
                    '''
                }
            }
        }

        // --------------------------------------------------
        // 12. DEBUG DEPLOYMENT IMAGE
        // --------------------------------------------------

        stage('Debug Deployment Image') {
            steps {
                withCredentials([
                    file(
                        credentialsId: 'kubeconfig',
                        variable: 'KUBECONFIG'
                    )
                ]) {
                    sh '''
                        set -eux

                        echo "Current Kubernetes context:"
                        kubectl config current-context

                        echo "Deployment container names and images:"

                        kubectl get deployment medicine-reminder \
                          -n medicine-reminder \
                          -o jsonpath='{.spec.template.spec.containers[*].name}{"\\n"}{.spec.template.spec.containers[*].image}{"\\n"}'

                        echo "Extracting image using jq:"

                        kubectl get deployment medicine-reminder \
                          -n medicine-reminder \
                          -o json |
                        jq -er --arg container "medicine-reminder" '
                          .spec.template.spec.containers[]
                          | select(.name == $container)
                          | .image
                        '
                    '''
                }
            }
        }

        // --------------------------------------------------
        // 13. KUBERNETES DEPLOYMENT AND SMOKE TEST
        // --------------------------------------------------

        stage('Deploy and Smoke Test') {
            steps {
                withCredentials([
                    file(
                        credentialsId: 'kubeconfig',
                        variable: 'KUBECONFIG'
                    )
                ]) {
                    script {

                        echo 'Checking Kubernetes context...'

                        sh '''
                            set -eu

                            kubectl config current-context

                            echo "Checking application Deployment..."

                            kubectl get deployment ${DEPLOYMENT} \
                              -n ${NAMESPACE}
                        '''

                        // ----------------------------------
                        // CAPTURE PREVIOUSLY DEPLOYED IMAGE
                        // ----------------------------------

                        echo 'Capturing currently deployed image...'

                        def previousImage = sh(
                            script: '''
                                set -eu

                                IMAGE=$(kubectl get deployment "${DEPLOYMENT}" \
                                  -n "${NAMESPACE}" \
                                  -o jsonpath="{.spec.template.spec.containers[?(@.name==\\"${CONTAINER_NAME}\\")].image}")

                                echo "Image retrieved from Kubernetes: ${IMAGE}" >&2

                                if [ -z "$IMAGE" ] || [ "$IMAGE" = "null" ]; then
                                    echo "ERROR: Previous deployed image is empty." >&2
                                    exit 1
                                fi

                                printf '%s' "$IMAGE"
                            ''',
                            returnStdout: true
                        ).trim()

                        echo "Previous deployed image captured: ${previousImage}"

                        if (!previousImage || previousImage == 'null') {
                            error('Previous image not found. Deployment aborted.')
                        }

                        env.PREVIOUS_IMAGE = previousImage

                        // Set only after successful image capture.
                        env.DEPLOYMENT_ATTEMPTED = 'true'

                        // ----------------------------------
                        // APPLY AND UPDATE DEPLOYMENT
                        // ----------------------------------

                        echo "Deploying ${IMAGE_NAME}:${BUILD_NUMBER}"

                        sh '''
                            set -eu

                            kubectl apply \
                              -f k8s/medicine-reminder.yaml

                            kubectl set image \
                              deployment/${DEPLOYMENT} \
                              ${CONTAINER_NAME}=${IMAGE_NAME}:${BUILD_NUMBER} \
                              -n ${NAMESPACE}

                            kubectl rollout status \
                              deployment/${DEPLOYMENT} \
                              -n ${NAMESPACE} \
                              --timeout=180s
                        '''

                        // ----------------------------------
                        // SMOKE TEST
                        // ----------------------------------

                        echo 'Running application smoke test...'

                        sh '''
                            set -eu

                            for i in $(seq 1 12); do

                                if curl -fsS \
                                  --max-time 5 \
                                  "${SMOKE_TEST_URL}" \
                                  -o /dev/null; then

                                    echo "Smoke test passed."
                                    exit 0
                                fi

                                echo "Smoke test attempt ${i}/12 failed."
                                sleep 5
                            done

                            echo "Smoke test failed."
                            exit 1
                        '''
                    }
                }
            }
        }
    }

    // ------------------------------------------------------
    // POST ACTIONS
    // ------------------------------------------------------

    post {

        always {
            archiveArtifacts(
                artifacts: 'reports/*.json',
                allowEmptyArchive: true
            )
        }

        success {
            echo 'Production CI/CD pipeline completed successfully.'
        }

        unsuccessful {
            script {

                // ------------------------------------------
                // AUTOMATIC ROLLBACK
                // ------------------------------------------

                if (
                    env.DEPLOYMENT_ATTEMPTED == 'true' &&
                    env.PREVIOUS_IMAGE?.trim()
                ) {

                    echo 'Deployment unsuccessful.'
                    echo "Rolling back to: ${env.PREVIOUS_IMAGE}"

                    withCredentials([
                        file(
                            credentialsId: 'kubeconfig',
                            variable: 'KUBECONFIG'
                        )
                    ]) {

                        sh '''
                            set -eu

                            echo "Restoring previous image..."

                            kubectl set image \
                              deployment/${DEPLOYMENT} \
                              ${CONTAINER_NAME}=${PREVIOUS_IMAGE} \
                              -n ${NAMESPACE}

                            echo "Waiting for rollback rollout..."

                            kubectl rollout status \
                              deployment/${DEPLOYMENT} \
                              -n ${NAMESPACE} \
                              --timeout=180s

                            echo "Verifying restored image..."

                            ACTUAL_IMAGE=$(kubectl get deployment ${DEPLOYMENT} \
                              -n ${NAMESPACE} \
                              -o json |
                              jq -er --arg container "${CONTAINER_NAME}" '
                                .spec.template.spec.containers[]
                                | select(.name == $container)
                                | .image
                              ')

                            echo "Expected image: ${PREVIOUS_IMAGE}"
                            echo "Actual image: ${ACTUAL_IMAGE}"

                            test "$ACTUAL_IMAGE" = "$PREVIOUS_IMAGE"

                            echo "Checking application after rollback..."

                            for i in $(seq 1 12); do

                                if curl -fsS \
                                  --max-time 5 \
                                  "${SMOKE_TEST_URL}" \
                                  -o /dev/null; then

                                    echo "Rollback smoke test passed."
                                    break
                                fi

                                if [ "$i" -eq 12 ]; then
                                    echo "Rollback smoke test failed."
                                    exit 1
                                fi

                                sleep 5
                            done

                            echo "Final Deployment status:"
                            kubectl get deployment ${DEPLOYMENT} \
                              -n ${NAMESPACE}

                            echo "Final Pod status:"
                            kubectl get pods -n ${NAMESPACE}
                        '''
                    }

                } else {

                    echo 'No deployment rollback required.'
                    echo 'Deployment was not attempted or previous image was not captured.'
                }
            }
        }
    }
}
