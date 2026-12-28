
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

        stage('Checkout') {
            steps {
                git branch: 'main',
                    url: 'https://github.com/sailiash242403/medicine_reminder.git'
            }
        }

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

        stage('Unit Tests and Coverage') {
            steps {
                sh '''
                    set -eu
                    go test -v -coverprofile=coverage.out ./...
                    go tool cover -func=coverage.out
                '''
            }
        }

        stage('Go Vet') {
            steps {
                sh '''
                    set -eu
                    go vet ./...
                '''
            }
        }

        stage('Trivy Filesystem Scan') {
            steps {
                sh '''
                    set -eu

                    mkdir -p reports

                    trivy fs \
                      --scanners vuln,misconfig \
                      --exit-code 0 \
                      --format json \
                      --output reports/trivy-fs-report.json .

                    trivy fs \
                      --scanners secret \
                      --exit-code 0 \
                      --format table .
                '''
            }
        }

        stage('SonarQube Analysis') {
            steps {
                script {
                    def scannerHome = tool 'SonarScanner'

                    withSonarQubeEnv('SonarQube') {
                        sh "${scannerHome}/bin/sonar-scanner"
                    }
                }
            }
        }

        stage('Quality Gate') {
            steps {
                timeout(time: 5, unit: 'MINUTES') {
                    waitForQualityGate abortPipeline: true
                }
            }
        }

        stage('Docker Build') {
            steps {
                sh '''
                    set -eu

                    docker build \
                      -t ${IMAGE_NAME}:${BUILD_NUMBER} \
                      -t ${IMAGE_NAME}:latest .
                '''
            }
        }

        stage('Trivy Docker Image Scan') {
            steps {
                sh '''
                    set -eu

                    echo "Scanning Docker image..."

                    trivy image \
                      --scanners vuln \
                      --severity HIGH,CRITICAL \
                      --exit-code 1 \
                      --format json \
                      --output reports/trivy-image-report.json \
                      ${IMAGE_NAME}:${BUILD_NUMBER}
                '''
            }
        }

        stage('Docker Push') {
            steps {
                withCredentials([
                    usernamePassword(
                        credentialsId: 'dockerhub-creds',
                        usernameVariable: 'DOCKER_USER',
                        passwordVariable: 'DOCKER_TOKEN'
                    )
                ]) {
                    sh '''
                        set -eu
                        set +x

                        echo "$DOCKER_TOKEN" | docker login \
                          -u "$DOCKER_USER" \
                          --password-stdin

                        docker push ${IMAGE_NAME}:${BUILD_NUMBER}
                        docker push ${IMAGE_NAME}:latest

                        docker logout
                    '''
                }
            }
        }

        stage('Deploy and Smoke Test') {
            steps {
                script {
                    withCredentials([
                        file(
                            credentialsId: 'kubeconfig',
                            variable: 'KUBECONFIG'
                        )
                    ]) {

                        echo "Capturing currently deployed image..."

                        env.PREVIOUS_IMAGE = sh(
                            script: '''
                                set -eu

                                kubectl get deployment ${DEPLOYMENT} \
                                  -n ${NAMESPACE} \
                                  -o jsonpath='{.spec.template.spec.containers[?(@.name=="medicine-reminder")].image}'
                            ''',
                            returnStdout: true
                        ).trim()

                        if (!env.PREVIOUS_IMAGE) {
                            error(
                                'Previous image not found. Deployment aborted.'
                            )
                        }

                        echo "Previous image: ${env.PREVIOUS_IMAGE}"
                        echo "New image: ${IMAGE_NAME}:${BUILD_NUMBER}"

                        // Enable rollback after successfully capturing old image.
                        env.DEPLOYMENT_ATTEMPTED = 'true'

                        sh '''
                            set -eu

                            echo "Applying Kubernetes deployment manifest..."

                            kubectl apply \
                              -f k8s/medicine-reminder.yaml

                            echo "Deploying new application image..."

                            kubectl set image \
                              deployment/${DEPLOYMENT} \
                              ${CONTAINER_NAME}=${IMAGE_NAME}:${BUILD_NUMBER} \
                              -n ${NAMESPACE}

                            echo "Waiting for deployment rollout..."

                            kubectl rollout status \
                              deployment/${DEPLOYMENT} \
                              -n ${NAMESPACE} \
                              --timeout=180s

                            echo "Starting application HTTP smoke test..."

                            ATTEMPT=1
                            MAX_ATTEMPTS=12

                            while [ "$ATTEMPT" -le "$MAX_ATTEMPTS" ]; do

                                if curl -fsS \
                                  --max-time 10 \
                                  "${SMOKE_TEST_URL}" \
                                  -o /dev/null; then

                                    echo "Application smoke test passed."
                                    exit 0
                                fi

                                echo "Smoke test attempt ${ATTEMPT} failed."

                                ATTEMPT=$((ATTEMPT + 1))
                                sleep 5
                            done

                            echo "Application smoke test failed."
                            exit 1
                        '''
                    }
                }
            }
        }
    }

    post {

        always {
            archiveArtifacts artifacts: 'reports/*.json',
                             allowEmptyArchive: true
        }

        success {
            echo '''
            Medicine Reminder CI/CD pipeline completed successfully.
            New application image deployed and smoke test passed.
            '''
        }

        unsuccessful {
            echo '''
            Pipeline unsuccessful.
            Checking whether automatic deployment rollback is required.
            '''

            script {

                if (env.DEPLOYMENT_ATTEMPTED == 'true' &&
                    env.PREVIOUS_IMAGE?.trim()) {

                    withCredentials([
                        file(
                            credentialsId: 'kubeconfig',
                            variable: 'KUBECONFIG'
                        )
                    ]) {

                        echo "Rolling back to: ${env.PREVIOUS_IMAGE}"

                        sh '''
                            set -eu

                            echo "Restoring previous application image..."

                            kubectl set image \
                              deployment/${DEPLOYMENT} \
                              ${CONTAINER_NAME}="${PREVIOUS_IMAGE}" \
                              -n ${NAMESPACE}

                            echo "Waiting for rollback rollout..."

                            kubectl rollout status \
                              deployment/${DEPLOYMENT} \
                              -n ${NAMESPACE} \
                              --timeout=180s

                            echo "Verifying restored image..."

                            RESTORED_IMAGE=$(kubectl get deployment \
                              ${DEPLOYMENT} \
                              -n ${NAMESPACE} \
                              -o jsonpath='{.spec.template.spec.containers[?(@.name=="medicine-reminder")].image}')

                            echo "Expected image: ${PREVIOUS_IMAGE}"
                            echo "Restored image: ${RESTORED_IMAGE}"

                            test "$RESTORED_IMAGE" = "$PREVIOUS_IMAGE"

                            echo "Checking application after rollback..."

                            ATTEMPT=1
                            MAX_ATTEMPTS=12

                            while [ "$ATTEMPT" -le "$MAX_ATTEMPTS" ]; do

                                if curl -fsS \
                                  --max-time 10 \
                                  "${SMOKE_TEST_URL}" \
                                  -o /dev/null; then

                                    echo "Rollback smoke test passed."
                                    break
                                fi

                                echo "Rollback smoke test attempt ${ATTEMPT} failed."

                                ATTEMPT=$((ATTEMPT + 1))
                                sleep 5
                            done

                            if [ "$ATTEMPT" -gt "$MAX_ATTEMPTS" ]; then
                                echo "Rollback smoke test failed."
                                exit 1
                            fi

                            echo "Final deployment status:"

                            kubectl get deployment \
                              ${DEPLOYMENT} \
                              -n ${NAMESPACE}

                            kubectl get pods \
                              -n ${NAMESPACE}

                            echo "Automatic rollback verification completed."
                        '''
                    }

                } else {
                    echo '''
                    No deployment rollback required.
                    Deployment was not attempted or previous image was unavailable.
                    '''
                }
            }
        }
    }
}
